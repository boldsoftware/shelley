package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelley.exe.dev/db"
)

// A message a program sends reaches the model inside <automated_message>,
// naming the sender, while the stored text stays what was sent and the message
// is not one of those the user typed: it is neither shown as theirs nor a
// reply target.
func TestAutomatedChatIsMarkedForModelAndIsNotATypedMessage(t *testing.T) {
	server, database, _ := newTestServer(t)
	held := newHeldLLMService()
	server.llmManager = &testLLMManager{service: held}
	t.Cleanup(func() { stopActiveConversationLoops(server) })

	target, err := database.CreateConversation(t.Context(), strPtr("assistant"), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Neither the target's parent nor its subagent: only a conversation whose
	// tools ran `shelley client chat` into the target.
	other, err := database.CreateConversation(t.Context(), strPtr(`circus & "co"`), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		request ChatRequest
		trusted bool
		open    string
	}{
		{
			name:    "a program that names itself",
			request: ChatRequest{Message: "3 new <items> & a page", Source: "  slack-watch "},
			open:    `<automated_message source="slack-watch">`,
		},
		{
			name:    "a command run by an unrelated conversation's tools",
			request: ChatRequest{Message: "backport is <ready> & tested", SenderConversationID: other.ConversationID},
			trusted: true,
			open:    `<automated_message source="circus &amp; &#34;co&#34;" conversation_id="` + other.ConversationID + `">`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.request.Model = "predictable"
			raw := tc.request.Message
			body := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(raw)
			wrapped := tc.open + "\n" + body + "\n</automated_message>"

			w := httptest.NewRecorder()
			server.handleChatConversation(w, senderChatRequest(t, target.ConversationID, tc.request, tc.trusted), target.ConversationID)
			if w.Code != http.StatusAccepted {
				t.Fatalf("chat status = %d: %s", w.Code, w.Body.String())
			}
			call := held.waitCall(t, wrapped)
			if !requestHasText(call.request, wrapped) {
				t.Fatalf("model request did not contain %q: %#v", wrapped, call.request.Messages)
			}

			message := userMessageContaining(t, database, target.ConversationID, raw)
			if got := messageText(storedLLMMessage(t, message)); got != raw {
				t.Fatalf("stored user message = %q, want what was sent %q", got, raw)
			}
			typed, err := database.ListTypedUserMessages(t.Context(), target.ConversationID)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range typed {
				if row.MessageID == message.MessageID {
					t.Fatalf("automated message %q is listed as typed by the user", raw)
				}
			}
			releaseAndWaitIdle(t, server, target.ConversationID, call)
		})
	}
}

// A subagent's report stays a subagent's report when its sender also names a
// source: the parent's handling of reports depends on that marking.
func TestNamedSourceDoesNotReplaceSubagentProvenance(t *testing.T) {
	server, database, _ := newTestServer(t)
	held := newHeldLLMService()
	server.llmManager = &testLLMManager{service: held}
	t.Cleanup(func() { stopActiveConversationLoops(server) })

	parent, err := database.CreateConversation(t.Context(), strPtr("parent"), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.CreateSubagentConversation(t.Context(), "backend", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}

	wrapped := `<subagent_message conversation_id="` + child.ConversationID + `" slug="backend">` + "\nreport\n</subagent_message>"
	w := httptest.NewRecorder()
	server.handleChatConversation(w, senderChatRequest(t, parent.ConversationID, ChatRequest{
		Message:              "report",
		Model:                "predictable",
		SenderConversationID: child.ConversationID,
		Source:               "nightly",
	}, true), parent.ConversationID)
	if w.Code != http.StatusAccepted {
		t.Fatalf("chat status = %d: %s", w.Code, w.Body.String())
	}
	call := held.waitCall(t, wrapped)
	if requestHasText(call.request, "<automated_message") {
		t.Fatalf("subagent report reached the model as automated: %#v", call.request.Messages)
	}
	releaseAndWaitIdle(t, server, parent.ConversationID, call)
}

// A source is shown as a name, so one that could not be read as a name is
// refused and nothing is recorded.
func TestChatRejectsSourceThatIsNotAName(t *testing.T) {
	server, database, _ := newTestServer(t)
	target, err := database.CreateConversation(t.Context(), strPtr("assistant"), true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{
		"too long":          strings.Repeat("s", maxAutomatedSourceLen+1),
		"control character": "slack\nwatch",
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			server.handleChatConversation(w, senderChatRequest(t, target.ConversationID, ChatRequest{
				Message: "refused " + name,
				Model:   "predictable",
				Source:  source,
			}, false), target.ConversationID)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("chat status = %d, want 400: %s", w.Code, w.Body.String())
			}
			if message := userMessageContaining(t, database, target.ConversationID, "refused "+name); message != nil {
				t.Fatalf("refused message was recorded: %#v", message)
			}
		})
	}
}

// A timer that starts a new conversation, rather than waking an existing one,
// is marked the same way.
func TestNewConversationStartedByProgramIsMarkedAutomated(t *testing.T) {
	server, database, _ := newTestServer(t)
	held := newHeldLLMService()
	server.llmManager = &testLLMManager{service: held}
	t.Cleanup(func() { stopActiveConversationLoops(server) })

	wrapped := `<automated_message source="nightly-report">` + "\nwrite the report\n</automated_message>"
	body, err := json.Marshal(NewConversationRequest{ChatRequest: ChatRequest{
		Message: "write the report",
		Model:   "predictable",
		Source:  "nightly-report",
	}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/conversations/new", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.handleNewConversation(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("new conversation status = %d: %s", w.Code, w.Body.String())
	}
	var created struct {
		ConversationID string `json:"conversation_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ConversationID == "" {
		t.Fatalf("decode new conversation response %q: %v", w.Body.String(), err)
	}

	call := held.waitCall(t, wrapped)
	if !requestHasText(call.request, wrapped) {
		t.Fatalf("model request did not contain %q: %#v", wrapped, call.request.Messages)
	}
	typed, err := database.ListTypedUserMessages(t.Context(), created.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if len(typed) != 0 {
		t.Fatalf("a conversation only a program wrote to lists %d typed messages", len(typed))
	}
	releaseAndWaitIdle(t, server, created.ConversationID, call)
}
