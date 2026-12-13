package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"shelley.exe.dev/execfile"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/secretdetect"
)

func postStartSubagent(t *testing.T, server *Server, parentID, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	server.handleStartSubagent(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), parentID)
	return w
}

// startSubagent starts a subagent of parent through the API and returns it.
func startSubagent(t *testing.T, server *Server, database *db.DB, parent *generated.Conversation, body string) *generated.Conversation {
	t.Helper()
	w := postStartSubagent(t, server, parent.ConversationID, body)
	if w.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var resp struct {
		ConversationID string `json:"conversation_id"`
		Slug           string `json:"slug"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	child, err := database.GetConversationByID(t.Context(), resp.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if derefString(child.ParentConversationID) != parent.ConversationID || derefString(child.Slug) != resp.Slug || !isDelegatedSubagent(*child) {
		t.Fatalf("child = %+v, response = %+v; want a delegated subagent of %s", child, resp, parent.ConversationID)
	}
	return child
}

// A program starts a subagent of an idle conversation that has never had a
// turn. The subagent sees the task as its parent's, sent via the program; the
// parent hears nothing until the subagent's report, which wakes it.
func TestStartSubagentReportsToIdleParent(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	prompt := "message_parent_final: agenda <ready>"
	child := startSubagent(t, server, database, parent,
		`{"prompt":"`+prompt+`","slug":"Daily Agenda","source":"agenda-timer"}`)
	if got := derefString(child.Slug); got != "daily-agenda" {
		t.Fatalf("slug = %q, want daily-agenda", got)
	}

	wrapped := `<parent_message conversation_id="` + parent.ConversationID + `" slug="" via="agenda-timer">` +
		"\n" + xmlProvenanceText(prompt) + "\n</parent_message>"
	call := held.waitCall(t, wrapped)
	if n := len(listMessages(t, database, parent.ConversationID)); n != 0 {
		t.Fatalf("parent has %d messages before the report, want none", n)
	}
	call.Release()
	message := userMessageContaining(t, database, child.ConversationID, prompt)
	var data senderMessageUserData
	if err := json.Unmarshal(storedUserData(t, message), &data); err != nil {
		t.Fatal(err)
	}
	if data.SenderConversationID != parent.ConversationID || data.SenderRelationship != senderRelationshipParent || data.Via != "agenda-timer" {
		t.Fatalf("prompt user_data = %+v", data)
	}

	report := `<subagent_message conversation_id="` + child.ConversationID + `" slug="daily-agenda">` +
		"\nagenda &lt;ready&gt;\n</subagent_message>"
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, report))
	if n := countByType(listMessages(t, database, parent.ConversationID), db.MessageTypeUser); n != 1 {
		t.Fatalf("parent has %d user messages, want only the report", n)
	}
}

// A subagent the API started whose turn ends in an error before its report
// still reaches the parent, which never asked for it.
func TestStartSubagentErrorTellsParent(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	child := startSubagent(t, server, database, parent,
		`{"prompt":"error: boom","slug":"quiet-child","source":"agenda-timer"}`)
	wrapped := `<parent_message conversation_id="` + parent.ConversationID + `" slug="" via="agenda-timer">` +
		"\nerror: boom\n</parent_message>"
	held.waitCall(t, wrapped).Release()
	errText := messageText(waitForErrorRow(t, database, child.ConversationID))
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentErrorNotice(child, errText)))
}

// A subagent that fails to start reaches the parent, which never asked for
// it, as one whose turn ends in an error does, even after the user stopped
// the parent's earlier work: the start is new work.
func TestStartSubagentStartErrorTellsParent(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	server.mu.Lock()
	server.stoppedParents[parent.ConversationID] = true
	server.mu.Unlock()
	server.hooksDir = t.TempDir()
	hook := filepath.Join(server.hooksDir, hookNewConversation)
	if err := execfile.WriteFile(hook, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if w := postStartSubagent(t, server, parent.ConversationID, `{"prompt":"build the agenda","slug":"agenda","source":"agenda-timer"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", w.Code, w.Body.String())
	}
	subagents, err := database.GetSubagents(t.Context(), parent.ConversationID)
	if err != nil || len(subagents) != 1 {
		t.Fatalf("subagents = %+v, %v", subagents, err)
	}
	child := subagents[0]
	if got := derefString(child.Model); got != "predictable" {
		t.Fatalf("subagent model = %q, want the parent's, for a retry", got)
	}
	text := "agenda-timer started subagent agenda (" + child.ConversationID + ") for you, but it failed to start: " +
		"new-conversation hook: new-conversation hook " + hook + " failed: exit status 3 (stderr: )\n\n" +
		"To retry, send it its task with the subagent tool and the same slug. Its task:\n\nbuild the agenda"
	notice := `<shelley_subagent_error conversation_id="` + child.ConversationID + "\">\n" + xmlProvenanceText(text) + "\n</shelley_subagent_error>"
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, notice))
	if notices := subagentNotices(t, database, parent.ConversationID); len(notices) != 1 {
		t.Fatalf("notices = %+v, want one", notices)
	}
}

// A secret in the prompt is kept out of the subagent's messages, as in chat.
func TestStartSubagentExtractsSecrets(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	server.secrets.keyPath = filepath.Join(t.TempDir(), "secrets.key")
	child := startSubagent(t, server, database, parent,
		`{"prompt":"echo: `+testSecretValue+`","slug":"sec","source":"timer"}`)
	secrets, err := server.secrets.list(t.Context())
	if err != nil || len(secrets) != 1 {
		t.Fatalf("secrets = %+v, %v", secrets, err)
	}
	prompt := "echo: " + secretdetect.Marker(secrets[0].ID)
	userMessageContaining(t, database, child.ConversationID, prompt)
	held.waitCall(t, `<parent_message conversation_id="`+parent.ConversationID+`" slug="" via="timer">`+
		"\n"+xmlProvenanceText(prompt)+"\n</parent_message>").Release()
}

// A subagent gets what the parent's subagent tool would give it: the
// parent's settings, here edits to its profile that it hasn't had a turn to
// take, and directory, unless the request says otherwise. The parent is left
// to take the edits at its next turn.
func TestStartSubagentInheritsParentSettings(t *testing.T) {
	e := newProfileEnv(t)
	e.want(201, "POST", "/api/profiles", `{"name":"P","model":"model-a"}`)
	cwd := t.TempDir()
	var parent struct {
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new",
		`{"message":"hello","cwd":"`+cwd+`","conversation_options":{"profile":"P"}}`)), &parent); err != nil {
		t.Fatal(err)
	}
	e.waitTurn(parent.ConversationID, 0)
	e.want(200, "PUT", "/api/profiles/P", `{"model":"model-b","thinking_level":"high","tool_overrides":{"bash":"off"}}`)
	before := listMessages(t, e.database, parent.ConversationID)
	e.want(400, "POST", "/api/conversation/"+parent.ConversationID+"/subagent", `{"prompt":"hi","slug":"s","source":"timer","profile":"no-such-profile"}`)
	if p, err := e.database.GetConversationByID(t.Context(), parent.ConversationID); err != nil || derefString(p.Model) != "model-a" ||
		len(listMessages(t, e.database, parent.ConversationID)) != len(before) {
		t.Fatalf("a rejected request changed the parent: %+v, %v", p, err)
	}

	// start starts a subagent that reports at once and waits for the parent
	// to take the report.
	start := func(body string) (generated.Conversation, db.ConversationOptions) {
		t.Helper()
		before := len(listMessages(t, e.database, parent.ConversationID))
		var resp struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal([]byte(e.want(202, "POST", "/api/conversation/"+parent.ConversationID+"/subagent", body)), &resp); err != nil {
			t.Fatal(err)
		}
		e.waitTurn(parent.ConversationID, before)
		child, err := e.database.GetConversationByID(t.Context(), resp.ConversationID)
		if err != nil {
			t.Fatal(err)
		}
		return *child, db.ParseConversationOptions(child.ConversationOptions)
	}
	child, opts := start(`{"prompt":"message_parent_final: done","slug":"inherits","source":"timer"}`)
	if policy := opts.SubagentParentToolPolicy; derefString(child.Model) != "model-b" || derefString(child.Cwd) != cwd ||
		opts.ThinkingLevel != "high" || policy == nil || policy.Overrides["bash"] != "off" {
		t.Fatalf("subagent model %q, cwd %q, options %+v; want the parent's", derefString(child.Model), derefString(child.Cwd), opts)
	}
	other := t.TempDir()
	child, _ = start(`{"prompt":"message_parent_final: done","slug":"overrides","source":"timer","model":"model-a","cwd":"` + other + `"}`)
	if derefString(child.Model) != "model-a" || derefString(child.Cwd) != other {
		t.Fatalf("subagent model %q, cwd %q; want the request's", derefString(child.Model), derefString(child.Cwd))
	}
}

func TestStartSubagentRejects(t *testing.T) {
	server, database, _ := newTestServer(t)
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.CreateSubagentConversation(ctx, "existing", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateConversationModel(ctx, child.ConversationID, "predictable"); err != nil {
		t.Fatal(err)
	}
	legacy, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := database.CreateDraftConversation(ctx, nil, strPtr("predictable"), db.ConversationOptions{}, "draft text")
	if err != nil {
		t.Fatal(err)
	}
	archived, err := database.CreateConversation(ctx, nil, true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ArchiveConversation(ctx, archived.ConversationID); err != nil {
		t.Fatal(err)
	}
	ok := `"prompt":"hi","slug":"job","source":"timer"`
	for _, tc := range []struct {
		name, parentID, body string
		status               int
	}{
		{"unknown field", parent.ConversationID, `{` + ok + `,"reasoning":"low"}`, http.StatusBadRequest},
		{"no source", parent.ConversationID, `{"prompt":"hi","slug":"job"}`, http.StatusBadRequest},
		{"no prompt", parent.ConversationID, `{"slug":"job","source":"timer"}`, http.StatusBadRequest},
		{"bad slug", parent.ConversationID, `{"prompt":"hi","slug":"!!","source":"timer"}`, http.StatusBadRequest},
		{"relative cwd", parent.ConversationID, `{` + ok + `,"cwd":"tmp"}`, http.StatusBadRequest},
		{"unknown profile", parent.ConversationID, `{` + ok + `,"profile":"no-such-profile"}`, http.StatusBadRequest},
		{"continued with another model", parent.ConversationID, `{"prompt":"hi","slug":"existing","source":"timer","model":"other"}`, http.StatusBadRequest},
		{"unknown parent", "cNOPE", `{` + ok + `}`, http.StatusNotFound},
		{"archived parent", archived.ConversationID, `{` + ok + `}`, http.StatusConflict},
		{"subagent parent", child.ConversationID, `{` + ok + `}`, http.StatusConflict},
		{"parent without a model", legacy.ConversationID, `{` + ok + `}`, http.StatusConflict},
		{"draft parent", draft.ConversationID, `{` + ok + `}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if w := postStartSubagent(t, server, tc.parentID, tc.body); w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
	subagents, err := database.GetSubagents(ctx, parent.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(subagents) != 1 {
		t.Fatalf("parent has %d subagents, want only the existing one", len(subagents))
	}
}
