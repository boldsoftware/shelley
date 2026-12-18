package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

func seedHTMLBackendCall(t *testing.T, database *db.DB, convID, toolID, artifactID, backendID, command, dir string, rawToolInput json.RawMessage) {
	t.Helper()
	ctx := t.Context()
	if rawToolInput == nil {
		b, err := json.Marshal(map[string]any{"path": "view.html", "artifact_id": artifactID, "backend": command})
		if err != nil {
			t.Fatal(err)
		}
		rawToolInput = b
	}
	agentMsg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{{
			Type:      llm.ContentTypeToolUse,
			ID:        toolID,
			ToolName:  "output_html",
			ToolInput: rawToolInput,
		}},
	}
	if _, err := database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: convID,
		Type:           db.MessageTypeAgent,
		LLMData:        agentMsg,
	}); err != nil {
		t.Fatal(err)
	}
	userMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{{
			Type:      llm.ContentTypeToolResult,
			ToolUseID: toolID,
			Display: &claudetool.OutputIframeDisplay{
				ArtifactID: artifactID,
				Backend: &claudetool.HTMLBackend{
					ArtifactID: artifactID,
					ID:         backendID,
					Command:    command,
					Dir:        dir,
				},
				Type: "iframe",
				HTML: "<p>hi</p>",
			},
		}},
	}
	if _, err := database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: convID,
		Type:           db.MessageTypeUser,
		LLMData:        userMsg,
	}); err != nil {
		t.Fatal(err)
	}
}

func postHTMLCall(t *testing.T, srv *Server, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/html/call", bytes.NewReader(raw))
	srv.htmlBackend(w, req)
	return w
}

func TestHTMLBackend(t *testing.T) {
	srv, database, _ := newTestServer(t)
	ctx := t.Context()
	dir := t.TempDir()

	conv, err := database.CreateConversation(ctx, nil, true, &dir, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}

	// Malformed earlier output_html call must not break later valid calls.
	seedHTMLBackendCall(t, database, conv.ConversationID, "tu_bad", "app1", "b_bad", "cat", dir, json.RawMessage(`"not-an-object"`))
	// Older version, later superseded by tu_v2.
	seedHTMLBackendCall(t, database, conv.ConversationID, "tu_v1", "app1", "b_v1", "cat", dir, nil)
	seedHTMLBackendCall(t, database, conv.ConversationID, "tu_v2", "app1", "b_v2", "cat", dir, nil)

	// Flag off -> 404.
	if w := postHTMLCall(t, srv, map[string]any{
		"conversationId": conv.ConversationID,
		"toolUseId":      "tu_v2",
		"backend":        "b_v2",
		"input":          map[string]any{"ok": true},
	}); w.Code != http.StatusNotFound {
		t.Fatalf("flag off: got %d, want 404 (%s)", w.Code, w.Body.String())
	}

	// Enable flag.
	if err := database.SetFeatureFlagOverride(ctx, FlagHTMLViews.Name, "true"); err != nil {
		t.Fatal(err)
	}

	// Superseded version -> 403.
	if w := postHTMLCall(t, srv, map[string]any{
		"conversationId": conv.ConversationID,
		"toolUseId":      "tu_v1",
		"backend":        "b_v1",
		"input":          map[string]any{"ok": true},
	}); w.Code != http.StatusForbidden {
		t.Fatalf("superseded: got %d, want 403 (%s)", w.Code, w.Body.String())
	}

	// Newest version -> 200 and echoes JSON.
	w := postHTMLCall(t, srv, map[string]any{
		"conversationId": conv.ConversationID,
		"toolUseId":      "tu_v2",
		"backend":        "b_v2",
		"input":          map[string]any{"hello": "world"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("newest: got %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Shelley-HTML-Channel") == "" {
		t.Fatal("missing X-Shelley-HTML-Channel header")
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["hello"] != "world" {
		t.Fatalf("unexpected response: %s (%v)", w.Body.String(), err)
	}

	// Conversation with bash=off -> 403.
	noBashConv, err := database.CreateConversation(ctx, nil, true, &dir, nil, db.ConversationOptions{
		ToolOverrides: map[string]string{"bash": "off"},
	})
	if err != nil {
		t.Fatal(err)
	}
	seedHTMLBackendCall(t, database, noBashConv.ConversationID, "tu_nb", "app1", "b_nb", "cat", dir, nil)
	if w := postHTMLCall(t, srv, map[string]any{
		"conversationId": noBashConv.ConversationID,
		"toolUseId":      "tu_nb",
		"backend":        "b_nb",
		"input":          map[string]any{"ok": true},
	}); w.Code != http.StatusForbidden {
		t.Fatalf("bash=off: got %d, want 403 (%s)", w.Code, w.Body.String())
	}

	// Conversation with a VM -> 403.
	vmConv, err := database.CreateConversation(ctx, nil, true, &dir, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.BindConversationVM(ctx, vmConv.ConversationID, db.ProjectVM{SharedVM: "test-vm"}, dir); err != nil {
		t.Fatal(err)
	}
	seedHTMLBackendCall(t, database, vmConv.ConversationID, "tu_vm", "app1", "b_vm", "cat", dir, nil)
	if w := postHTMLCall(t, srv, map[string]any{
		"conversationId": vmConv.ConversationID,
		"toolUseId":      "tu_vm",
		"backend":        "b_vm",
		"input":          map[string]any{"ok": true},
	}); w.Code != http.StatusForbidden {
		t.Fatalf("vm conversation: got %d, want 403 (%s)", w.Code, w.Body.String())
	}

	// Stdout exceeding cap -> 502.
	seedHTMLBackendCall(t, database, conv.ConversationID, "tu_big", "app_big", "b_big", "head -c 3000000 /dev/zero | tr '\\0' 'a'", dir, nil)
	if w := postHTMLCall(t, srv, map[string]any{
		"conversationId": conv.ConversationID,
		"toolUseId":      "tu_big",
		"backend":        "b_big",
		"input":          map[string]any{"ok": true},
	}); w.Code != http.StatusBadGateway {
		t.Fatalf("stdout cap: got %d, want 502", w.Code)
	}
}
