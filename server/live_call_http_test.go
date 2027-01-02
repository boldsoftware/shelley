package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// liveProvider stands in for GPT-Live's session endpoint, minting a new
// session id per call.
func (e *liveMessageEnv) liveProvider() {
	var n atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"session":{"id":"live_%d"},"transport":{"type":"webrtc","sdp":"answer"}}`, n.Add(1))
	}))
	e.t.Cleanup(provider.Close)
	e.s.liveSessionURL, e.s.liveSessionClient = provider.URL, provider.Client()
}

func TestLiveSessionLosesToFinishedArchive(t *testing.T) {
	h := NewTestHarness(t)
	ctx := t.Context()
	conv, err := h.db.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	msg, err := h.db.CreateMessage(ctx, db.CreateMessageParams{ConversationID: id, Type: db.MessageTypeAgent, MarkAgentDone: true})
	if err != nil {
		t.Fatal(err)
	}
	end := db.TurnEnd{SequenceID: msg.SequenceID, Awaiting: db.AwaitingUser, WaitDetails: &db.WaitDetails{ArchiveReason: "verified_delivery"}}
	if _, err := h.db.RecordTurnEnd(ctx, id, end); err != nil {
		t.Fatal(err)
	}

	var providerRequests atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		providerRequests.Add(1)
		// Archive before returning the SDP answer.
		req := httptest.NewRequestWithContext(r.Context(), http.MethodPost, fmt.Sprintf("/api/conversation/%s/archive?finished_seq=%d", id, msg.SequenceID), nil)
		archive := httptest.NewRecorder()
		h.server.handleArchiveConversation(archive, req, id)
		if archive.Code != http.StatusOK {
			t.Errorf("archive during Live setup: %d %s", archive.Code, archive.Body.String())
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"session":{"id":"live_archive"},"transport":{"type":"webrtc","sdp":"answer"}}`)
	}))
	t.Cleanup(provider.Close)
	h.server.liveSessionURL = provider.URL

	for _, attempt := range []string{"racing archive", "already archived"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/conversation/"+id+"/live-session", strings.NewReader(`{"sdp":"v=0"}`))
		w := httptest.NewRecorder()
		h.server.handleLiveSession(w, req, id)
		if w.Code != http.StatusConflict {
			t.Fatalf("Live setup %s: got %d, want 409: %s", attempt, w.Code, w.Body.String())
		}
	}
	if got := providerRequests.Load(); got != 1 {
		t.Errorf("provider got %d requests, want 1", got)
	}
	if h.server.liveCalls.get(id, "live_archive") != nil {
		t.Error("registered a Live call on an archived chat")
	}
}

func (e *liveMessageEnv) do(method, path, body string) (int, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("X-ExeDev-Email", "voice@example.com")
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(b))
}

// liveCallClient is a client's side of a call: the instructions it got.
type liveCallClient struct {
	e            *liveMessageEnv
	id, session  string
	path         string // /api/conversation/<id>/live-session/<session>
	instructions chan string
	ended        chan struct{} // closes when the latest stream ends
}

// startCall starts a call and attaches to its instruction stream.
func (e *liveMessageEnv) startCall(conversationID, settings string) *liveCallClient {
	e.t.Helper()
	code, body := e.post("/api/conversation/"+conversationID+"/live-session", `{"sdp":"v=0\r\nm=audio test"`+settings+`}`)
	var session struct {
		Session struct{ ID string } `json:"session"`
	}
	if err := json.Unmarshal([]byte(body), &session); code != http.StatusCreated || err != nil {
		e.t.Fatalf("live-session: %d %s", code, body)
	}
	c := &liveCallClient{
		e: e, id: conversationID, session: session.Session.ID,
		path:         "/api/conversation/" + conversationID + "/live-session/" + session.Session.ID,
		instructions: make(chan string, 100),
	}
	c.attach("")
	return c
}

func (c *liveCallClient) attach(query string) {
	c.e.t.Helper()
	ctx, cancel := context.WithCancel(c.e.t.Context())
	c.e.t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.e.ts.URL+c.path+"/stream"+query, nil)
	resp, err := c.e.ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		c.e.t.Fatalf("stream: %v %+v", err, resp)
	}
	ended := make(chan struct{})
	c.ended = ended
	go func() {
		defer close(ended)
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				c.instructions <- describeLiveInstruction(c.e.t, []byte(data))
			}
		}
	}()
}

func (c *liveCallClient) events(events ...string) {
	c.e.t.Helper()
	if code, body := c.e.post(c.path+"/events", `{"events":[`+strings.Join(events, ",")+`]}`); code != http.StatusNoContent {
		c.e.t.Fatalf("events: %d %s", code, body)
	}
}

// expect waits for the next instructions.
func (c *liveCallClient) expect(want ...string) {
	c.e.t.Helper()
	c.expectWithin(15*time.Second, want...)
}

// expectWithin is expect with its own limit for each instruction, for those
// that wait on a progress timer.
func (c *liveCallClient) expectWithin(limit time.Duration, want ...string) {
	c.e.t.Helper()
	for _, w := range want {
		select {
		case got := <-c.instructions:
			if !strings.HasPrefix(got, w) {
				c.e.t.Fatalf("instruction %q, want %q…", got, w)
			}
		case <-time.After(limit):
			c.e.t.Fatalf("no instruction; want %q", w)
		}
	}
}

// A call relays Live's events; the server decides the task, delivers it
// through chat, and tells Live what came of it and what the backend says.
func TestLiveCallOverHTTP(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	slug := "voice-call"
	conv, err := e.database.CreateConversation(t.Context(), &slug, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	if _, err := e.database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: db.MessageTypeUser, LLMData: llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{llm.StringContent("before the call")}}}); err != nil {
		t.Fatal(err)
	}

	// The probe, and calls the server doesn't have.
	base := "/api/conversation/" + id + "/live-session/"
	for _, tt := range []struct {
		method, path, body string
		code               int
		reply              string
	}{
		{"POST", base + "probe/events", "", 400, "Invalid live events"},
		{"POST", base + "probe/events", `{"events":[]}`, 400, "Invalid live events"},
		{"POST", base + "probe/events", `{"events":["text"]}`, 400, "Invalid live events"},
		{"POST", base + "probe/events", `{"events":[{"type":"session.started"}]}`, 404, "Live call not found"},
		{"GET", base + "probe/stream", "", 404, "Live call not found"},
		{"DELETE", base + "probe", "", 204, ""},
	} {
		if code, body := e.do(tt.method, tt.path, tt.body); code != tt.code || body != tt.reply {
			t.Errorf("%s %s %s = %d %q", tt.method, tt.path, tt.body, code, body)
		}
	}

	call := e.startCall(id, "")
	if code, _ := e.do("GET", "/api/conversation/other"+strings.TrimPrefix(call.path, "/api/conversation/"+id)+"/stream", ""); code != 404 {
		t.Errorf("another conversation's call: %d", code)
	}
	call.events(
		`{"type":"session.started"}`,
		`{"type":"session.output_transcript.delta","delta":"Hi!","start_ms":0,"end_ms":400}`,
		`{"type":"session.input_transcript.delta","delta":"Run the","start_ms":1000,"end_ms":1500}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":1500}`,
	)
	call.events(`{"type":"session.input_transcript.delta","delta":" tests.","start_ms":1500,"end_ms":1900}`)
	call.expect("activity: true")
	// The request points into the call's transcript, saved by now.
	message := "Spoken request:\nRun the tests." + exchange(1, 3, "LIVE: Hi!\nUSER: Run the tests.") + liveTranscriptReference(1)
	turn := e.held.waitCall(t, message)
	call.expect("error: null", "handoff 3:", "thinking [d1]: The backend accepted this task: Run the tests.", "activity: false")
	e.finish(id, turn)
	call.expect("commentary [d1]: Backend reply: ")
	call.events(`{"type":"session.output_transcript.delta","delta":"Got it.","start_ms":2000,"end_ms":2400}`)

	// What the user types reaches Live, as does its reply.
	if code, body := e.post("/api/conversation/"+id+"/chat", `{"message":"also lint it"}`); code != http.StatusAccepted {
		t.Fatal(code, body)
	}
	e.finish(id, e.held.waitCall(t, "also lint it"))
	call.expect("thinking [-]: New typed message to the backend: also lint it", "commentary [-]: Backend reply: ")

	// A stream that reconnects picks up after what it handled.
	first := call.ended
	call.attach("?after=6")
	<-first // the newer stream replaces it
	call.expect("thinking [-]: New typed message", "commentary [-]: Backend reply: ")

	if code, _ := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Errorf("hang up: %d", code)
	}
	<-call.ended
	// The whole call stays readable.
	if _, got := e.do("GET", "/api/conversation/"+id+"/call/1/transcript", ""); got != "1 Live: Hi!\n3 User: Run the tests.\n4 Live: Got it." {
		t.Errorf("transcript = %q", got)
	}
	if code, body := e.post(call.path+"/events", `{"events":[{"type":"session.started"}]}`); code != http.StatusNotFound {
		t.Errorf("events after hang-up: %d %s", code, body)
	}
	// Deleting the conversation deletes its calls' transcripts.
	if code, body := e.post("/api/conversation/"+id+"/delete", ""); code != http.StatusOK {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, got := e.do("GET", "/api/conversation/"+id+"/call/1/transcript", ""); code != http.StatusOK || got != "" {
		t.Errorf("transcript after delete = %d %q", code, got)
	}
}

func TestLiveCallToolProgressBeforeReply(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	if code, body := e.do("PUT", "/api/live-settings", `{"voice":"marin","speaking_pace":0,"progress_updates":true}`); code != http.StatusOK {
		t.Fatalf("enable progress: %d %s", code, body)
	}
	slug := "live-streaming-progress"
	conv, err := e.database.CreateConversation(t.Context(), &slug, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := e.startCall(conv.ConversationID, "")
	if code, body := e.post("/api/conversation/"+conv.ConversationID+"/chat", `{"message":"Check the implementation"}`); code != http.StatusAccepted {
		t.Fatalf("chat: %d %s", code, body)
	}
	turn := e.held.waitCall(t, "Check the implementation")
	call.expect("thinking [-]: New typed message to the backend: Check the implementation")
	e.s.streamPub.Broadcast(StreamResponse{
		ConversationID: "another-conversation",
		streamDeltas:   []llm.StreamDelta{{Type: "text", Text: "PRIVATE OTHER TASK"}},
	})
	e.s.streamPub.Broadcast(StreamResponse{
		ConversationID: conv.ConversationID,
		streamDeltas:   []llm.StreamDelta{{Type: "thinking", Text: "PRIVATE REASONING"}},
	})
	err = e.s.recordMessage(t.Context(), conv.ConversationID, llm.Message{
		Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeToolUse, ToolName: "bash", ToolInput: json.RawMessage(`{"command":"go test ./server"}`)}},
	}, "", llm.Usage{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-call.instructions:
		if !strings.Contains(got, "thinking") || !strings.Contains(got, "go test ./server") {
			t.Fatal(got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("tool activity never reached Live while the model was held")
	}
	call.expect("commentary [-]: " + liveProgressHeading)
	const note = "The timer starts after the first saved message; checking how to start it at handoff."
	err = e.s.recordMessage(t.Context(), conv.ConversationID, llm.Message{
		Role: llm.MessageRoleAssistant, Content: []llm.Content{llm.StringContent(note)},
	}, "", llm.Usage{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-call.instructions:
		if !strings.Contains(got, "thinking") || !strings.Contains(got, note) {
			t.Fatal(got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("public progress note never reached Live while the model was held")
	}
	call.expect("commentary [-]: " + liveProgressHeading)
	e.finish(conv.ConversationID, turn)
	call.expect("thinking [-]: Work evidence")
	call.expect("commentary [-]: " + liveResultHeading)
	e.do("DELETE", call.path, "")
	<-call.ended
}

// A call in a blank draft promotes it with the composer's selection on its
// first task, as the first typed send would.
func TestLiveCallStartsADraft(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	if code, body := e.post("/api/profiles", `{"name":"Personal","model":"predictable","system_prompt":"Be a helpful personal assistant.","tool_overrides":{"bash":"off"}}`); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	draft, err := e.database.CreateDraftConversation(t.Context(), nil, nil, db.ConversationOptions{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.database.UpdateConversationSlug(t.Context(), draft.ConversationID, "voice-draft", db.NameUser, ""); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	call := e.startCall(draft.ConversationID, `,"model":"predictable","cwd":"`+cwd+`","conversation_options":{"profile":"Personal","thinking_level":"high"}`)
	call.events(
		`{"type":"session.input_transcript.delta","delta":"inspect the project","start_ms":0,"end_ms":900}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":900}`,
	)
	turn := e.held.waitCall(t, "Spoken request:\ninspect the project"+exchange(1, 1, "USER: inspect the project")+liveTranscriptReference(1))
	if !strings.Contains(systemText(turn.request), "Be a helpful personal assistant.") {
		t.Error("main backend lost the profile's system prompt")
	}
	// The reply can arrive while the delivery is still in flight, ahead of
	// "activity: false", so finish the turn only once the call is idle.
	call.expect("activity: true", "error: null", "handoff 1:", "thinking [d1]: The backend accepted this task", "activity: false")
	e.finish(draft.ConversationID, turn)
	call.expect("commentary [d1]: Backend reply: ")
	row, err := e.database.GetConversationByID(t.Context(), draft.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	options := db.ParseConversationOptions(row.ConversationOptions)
	if row.IsDraft || derefString(row.Cwd) != cwd || derefString(row.Model) != "predictable" || options.Profile != "Personal" || options.ToolOverrides["bash"] != "off" || options.ThinkingLevel != "high" {
		t.Fatalf("first send settings: %+v options=%+v", row, options)
	}

	// Live closing the session ends the call.
	call.events(`{"type":"session.closed"}`)
	<-call.ended
}

func TestLiveCallSendsCompleteFreshExchange(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	slug := "voice-complete-exchange"
	conv, err := e.database.CreateConversation(t.Context(), &slug, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := e.startCall(conv.ConversationID, "")
	response := strings.Repeat("Complete Live response. ", 300) + "Finished."
	call.events(
		`{"type":"session.input_transcript.delta","delta":"Run tests","start_ms":0,"end_ms":500}`,
		fmt.Sprintf(`{"type":"session.output_transcript.delta","delta":%q,"start_ms":600,"end_ms":7000}`, response),
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":7000}`,
	)
	message := "Spoken request:\nRun tests" + exchange(1, 2, "USER: Run tests\nLIVE: "+response) + liveTranscriptReference(1)
	turn := e.held.waitCall(t, message)
	call.expect("activity: true", "error: null", "handoff 2:", "thinking [d1]: The backend accepted this task", "activity: false")
	e.finish(conv.ConversationID, turn)
	call.expect("commentary [d1]: Backend reply: ")
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	<-call.ended
}

func TestLiveTranscriptLateCaptionStaysForNextHandoff(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	slug := "voice-late-caption"
	conv, err := e.database.CreateConversation(t.Context(), &slug, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := e.startCall(conv.ConversationID, "")
	call.events(
		`{"type":"session.input_transcript.delta","delta":"Cap the panel","start_ms":0,"end_ms":500}`,
		`{"type":"session.output_transcript.delta","delta":"I'll make sure the live chat","start_ms":600,"end_ms":2000}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":2000}`,
	)
	message := "Spoken request:\nCap the panel" + exchange(1, 2, "USER: Cap the panel\nLIVE: I'll make sure the live chat") + liveTranscriptReference(1)
	turn := e.held.waitCall(t, message)
	call.expect("activity: true", "error: null", "handoff 2:", "thinking [d1]: The backend accepted this task", "activity: false")

	call.events(
		`{"type":"session.output_transcript.delta","delta":" panel doesn't get too tall.","start_ms":2000,"end_ms":3000}`,
		`{"type":"session.input_transcript.delta","delta":"Run tests","start_ms":4000,"end_ms":4500}`,
	)
	metadata, err := e.database.ListMessagesByType(t.Context(), conv.ConversationID, db.MessageTypeLiveTranscript)
	if err != nil || len(metadata) != 0 {
		t.Fatalf("late caption created metadata: %+v, %v", metadata, err)
	}
	users, err := e.database.ListMessagesByType(t.Context(), conv.ConversationID, db.MessageTypeUser)
	if err != nil || len(users) != 1 {
		t.Fatalf("late caption dispatched another task: %+v, %v", users, err)
	}
	var original llm.Message
	if err := json.Unmarshal([]byte(*users[0].LlmData), &original); err != nil {
		t.Fatal(err)
	}
	expectEqual(t, "original request is immutable", liveMessageText(original), message)

	e.finish(conv.ConversationID, turn)
	call.events(`{"type":"session.delegation.created","delegation":{"id":"d2","target":"client"},"offset_ms":4500}`)
	nextMessage := "Spoken request:\nRun tests" + exchange(1, 4, "USER: Cap the panel\nLIVE: I'll make sure the live chat\nLIVE: panel doesn't get too tall.\nUSER: Run tests") + liveTranscriptReference(1)
	next := e.held.waitCall(t, nextMessage)
	e.finish(conv.ConversationID, next)
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatal(code, body)
	}
	<-call.ended
}

func TestLiveDeliveryIdentitySurvivesQueueDrainAsTypedUserWork(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	conv, err := e.database.CreateConversation(t.Context(), nil, true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := e.s.getOrCreateConversationManager(t.Context(), conv.ConversationID, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.SetAgentWorking(true)
	deliveryID := uuid.NewString()
	e.s.mu.Lock()
	e.s.stoppedParents[conv.ConversationID] = true
	e.s.mu.Unlock()
	ctx := contextWithTurnUserData(t.Context(), liveDeliveryUserData{DeliveryID: deliveryID})
	message := llm.UserStringMessage("Spoken request:\nRun tests")
	if err := manager.QueueMessage(ctx, "predictable", message); err != nil {
		t.Fatal(err)
	}
	queued, err := e.database.GetQueuedMessages(t.Context(), conv.ConversationID)
	if err != nil || len(queued) != 1 || liveDeliveryIDFromUserData(queued[0].UserData) != deliveryID {
		t.Fatalf("queued delivery identity = %+v, %v", queued, err)
	}
	if !typedUserForLLM(message, queued[0].UserData) {
		t.Fatal("queued Live delivery stopped being an ordinary typed user turn")
	}
	e.s.mu.Lock()
	reopened := !e.s.stoppedParents[conv.ConversationID]
	e.s.mu.Unlock()
	if !reopened {
		t.Fatal("queued Live delivery did not reopen parent completions")
	}
	manager.SetAgentWorking(false)
	<-manager.drainPendingMessages()
	rows, err := e.database.ListTypedUserMessages(t.Context(), conv.ConversationID)
	if err != nil || len(rows) != 1 || liveDeliveryIDFromUserData([]byte(derefString(rows[0].UserData))) != deliveryID {
		t.Fatalf("saved typed delivery identity = %+v, %v", rows, err)
	}
	if _, ok, err := (userMessageFinder{db: e.database, conversationID: conv.ConversationID}).FindUserMessageBySequence(t.Context(), rows[0].SequenceID); err != nil || !ok {
		t.Fatalf("Live delivery lost reply-target semantics: %v, %v", ok, err)
	}
}

func TestLiveDeliveryImmediateModelInputHasSequenceID(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	conv, err := e.database.CreateConversation(t.Context(), nil, true, nil, strPtr("predictable"), db.ConversationOptions{
		ToolOverrides: map[string]string{"message_user": "on"},
	})
	if err != nil {
		t.Fatal(err)
	}
	code, receipt := e.post("/api/conversation/"+conv.ConversationID+"/live-message", `{"transcript":"Run tests"}`)
	var chat struct{ Message string }
	if err := json.Unmarshal([]byte(receipt), &chat); err != nil || code != http.StatusAccepted {
		t.Fatalf("delegation: %d %s", code, receipt)
	}
	rows, err := e.database.ListMessagesByType(t.Context(), conv.ConversationID, db.MessageTypeUser)
	if err != nil || len(rows) != 1 {
		t.Fatalf("stored user messages: %d, %v", len(rows), err)
	}
	var stored llm.Message
	if err := json.Unmarshal([]byte(*rows[0].LlmData), &stored); err != nil {
		t.Fatal(err)
	}
	if messageText(stored) != chat.Message {
		t.Fatal("sequence wrapper changed the stored request")
	}
	wrapped, err := messageWithSequenceID(stored, "", rows[0].SequenceID)
	if err != nil {
		t.Fatal(err)
	}
	call := e.held.waitCall(t, messageText(wrapped))
	e.finish(conv.ConversationID, call)
}

func TestLiveCallProgressDoesNotChangeBackendRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{"Off", false},
		{"On", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newLiveMessageEnv(t)
			e.liveProvider()
			if tc.enabled {
				if code, body := e.do("PUT", "/api/live-settings", `{"voice":"marin","speaking_pace":0,"progress_updates":true}`); code != http.StatusOK {
					t.Fatalf("save progress preference: %d %s", code, body)
				}
			}
			slug := "voice-progress-guidance"
			conv, err := e.database.CreateConversation(t.Context(), &slug, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			call := e.startCall(conv.ConversationID, "")
			call.events(
				`{"type":"session.input_transcript.delta","delta":"Check the implementation","start_ms":0,"end_ms":500}`,
				`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":500}`,
			)
			want := "Spoken request:\nCheck the implementation" + exchange(1, 1, "USER: Check the implementation") + liveTranscriptReference(1)
			turn := e.held.waitCall(t, want)
			expectEqual(t, "backend request", lastRequestUserText(turn.request), want)
			rows, err := e.database.ListMessagesByType(t.Context(), conv.ConversationID, db.MessageTypeUser)
			if err != nil || len(rows) != 1 {
				t.Fatalf("user messages: %d, %v", len(rows), err)
			}
			user, speech, full, err := liveDialogue(rows[0])
			if err != nil || !user || speech != "Spoken request:\nCheck the implementation" || full != want {
				t.Errorf("dialogue = %v, %q, %q, %v", user, speech, full, err)
			}
			e.finish(conv.ConversationID, turn)
			if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
				t.Fatalf("hang up: %d %s", code, body)
			}
			<-call.ended
		})
	}
}

func TestLiveProgressDirectWorker(t *testing.T) {
	e := newLiveMessageEnv(t)
	parent, err := e.database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.database.CreateSubagentConversation(t.Context(), "schema-inventory", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.s.getOrCreateConversationManager(t.Context(), child.ConversationID, ""); err != nil {
		t.Fatal(err)
	}
	call := newLiveCall("worker-test", parent.ConversationID, 0, nil, nil, e.s.logger)
	call.progressEnabled = true
	e.s.liveCalls.add(call)
	defer call.end("done")
	row := progressMessage(t, "agent", llm.Message{Content: []llm.Content{llm.StringContent("PRIVATE worker note"), {Type: llm.ContentTypeToolUse, ID: "read", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"rg PRIVATE llm/gem/gem.go"}`)}}})
	excluded := progressMessage(t, "agent", llm.Message{Content: []llm.Content{{Type: llm.ContentTypeToolUse, ToolName: "bash", ToolInput: json.RawMessage(`{"command":"cat excluded.go"}`)}}})
	excluded.ExcludedFromContext = true
	notify := func() { e.s.notifySubscribers(t.Context(), child.ConversationID, row, excluded) }
	notify()
	if call.tick != nil {
		t.Fatal("worker started an idle parent timer")
	}
	call.observeWorking(true)
	other := *child
	other.ParentConversationID = strPtr("another-parent")
	e.s.liveCalls.workerActivity(other, []generated.Message{row})
	transcription := *child
	transcription.ConversationOptions = `{"kind":"transcription"}`
	e.s.liveCalls.workerActivity(transcription, []generated.Message{row})
	if len(call.progressSeen) != 0 {
		t.Fatal("unrelated worker reached call")
	}
	notify()
	notify()
	if got := strings.Join(call.progressSeen, "\n"); !strings.Contains(got, "Worker "+child.ConversationID) || !strings.Contains(got, "rg PRIVATE") || strings.Contains(got, "PRIVATE worker note") || strings.Contains(got, "excluded.go") {
		t.Fatal(got)
	}
	if len(call.progressSeen) != 1 {
		t.Fatal("duplicate worker event")
	}
	result := progressMessage(t, "user", llm.Message{Content: []llm.Content{{Type: llm.ContentTypeToolResult, ToolUseID: "read", ToolError: true}}})
	e.s.liveCalls.workerActivity(*child, []generated.Message{result})
	if got := strings.Join(call.progressSeen, "\n"); !strings.Contains(got, "[read]") || !strings.Contains(got, "tool_error=true") {
		t.Fatal(got)
	}
	call.observeWorking(false)
	notify()
	if call.tick != nil || len(call.progressSeen) != 0 {
		t.Fatal("worker reactivated parent")
	}
}

func TestLiveEarlyPublicCommentaryWhileRequestIsRunning(t *testing.T) {
	e := newLiveMessageEnv(t)
	e.liveProvider()
	if code, body := e.do("PUT", "/api/live-settings", `{"voice":"marin","speaking_pace":0,"progress_updates":true}`); code != 200 {
		t.Fatal(code, body)
	}
	conv, err := e.database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := e.startCall(conv.ConversationID, "")
	defer e.do("DELETE", call.path, "")
	if code, body := e.post("/api/conversation/"+conv.ConversationID+"/chat", `{"message":"compare the schemas"}`); code != http.StatusAccepted {
		t.Fatal(code, body)
	}
	turn := e.held.waitCall(t, "compare the schemas")
	defer turn.Release()
	call.expect("thinking [-]: New typed message")
	if turn.request.OnPublicProgress == nil {
		t.Fatal("missing commentary callback")
	}
	turn.request.OnPublicProgress(llm.PublicProgress{WebLookupID: "lookup-1", WebAction: "open_page"})
	call.expect("thinking [-]: Work evidence")
	call.expect("commentary [-]: " + liveProgressHeading)
	turn.request.OnPublicProgress(llm.PublicProgress{Commentary: "Both versions passed the same four tool calls."})
	call.expect("thinking [-]: Work evidence")
	call.expect("commentary [-]: " + liveProgressHeading)
	e.finish(conv.ConversationID, turn)
	call.expect("thinking [-]: Work evidence")
	call.expect("commentary [-]: " + liveResultHeading)
}

// In a conversation where message_user is on, the agent's reply is a
// message_user call, not end-of-turn text. A call hears it as commentary, and
// a session that starts later gets it in its history.
func TestLiveCallRelaysMessageUserReply(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	conv, err := e.database.CreateConversation(t.Context(), nil, true, nil, strPtr("predictable"), db.ConversationOptions{
		ToolOverrides: map[string]string{"message_user": "on"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	call := e.startCall(id, "")
	call.events(
		`{"type":"session.started"}`,
		`{"type":"session.input_transcript.delta","delta":"Run the","start_ms":1000,"end_ms":1500}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":1500}`,
	)
	call.events(`{"type":"session.input_transcript.delta","delta":" tests.","start_ms":1500,"end_ms":1900}`)
	call.expect("activity: true", "error: null", "handoff 2:", "thinking [d1]: The backend accepted this task: Run the tests.", "activity: false")

	rows, err := e.database.ListMessagesByType(t.Context(), id, db.MessageTypeUser)
	if err != nil || len(rows) != 1 {
		t.Fatalf("stored user messages: %d, %v", len(rows), err)
	}
	var request llm.Message
	if err := json.Unmarshal([]byte(*rows[0].LlmData), &request); err != nil {
		t.Fatal(err)
	}
	wrapped, err := messageWithSequenceID(request, "", rows[0].SequenceID)
	if err != nil {
		t.Fatal(err)
	}
	turn := e.held.waitCall(t, messageText(wrapped))
	// The agent answers through message_user and ends its turn.
	turn.response = &llm.Response{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{{
			ID: "tool_message_user", Type: llm.ContentTypeToolUse, ToolName: "message_user",
			ToolInput: json.RawMessage(`{"text":"The tests pass.","end_turn":true}`),
		}},
		StopReason: llm.StopReasonToolUse,
	}
	e.finish(id, turn)

	// Checked before the instruction wait, so a missing reply cannot hide it.
	items, _, err := e.s.liveContext(t.Context(), id, false)
	if err != nil {
		t.Fatal(err)
	}
	replied := false
	for _, item := range items {
		for _, c := range item.Content {
			replied = replied || item.Role == "assistant" && c.Text == "The tests pass."
		}
	}
	if !replied {
		t.Errorf("liveContext has no assistant item with the reply: %+v", items)
	}
	call.expect("commentary [d1]: Backend reply: The tests pass.")
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatalf("hang up: %d %s", code, body)
	}
	<-call.ended
}

// liveHTTPProvider is liveProvider that also sends the input of each session
// it creates, the history Live starts with, on the returned channel.
func (e *liveMessageEnv) liveHTTPProvider() <-chan []liveHistoryItem {
	inputs := make(chan []liveHistoryItem, 10)
	var n atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Session struct {
				Input []liveHistoryItem `json:"input"`
			} `json:"session"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			e.t.Error(err)
		}
		inputs <- req.Session.Input
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"session":{"id":"live_%d"},"transport":{"type":"webrtc","sdp":"answer"}}`, n.Add(1))
	}))
	e.t.Cleanup(provider.Close)
	e.s.liveSessionURL, e.s.liveSessionClient = provider.URL, provider.Client()
	return inputs
}

// liveHTTPHistory starts a call and returns the dialogue its session starts
// with, as "role: text", without the greeting that ends it. It hangs up the
// call, which nothing else would.
func (e *liveMessageEnv) liveHTTPHistory(inputs <-chan []liveHistoryItem, conversationID string) []string {
	e.t.Helper()
	code, body := e.post("/api/conversation/"+conversationID+"/live-session", `{"sdp":"v=0\r\nm=audio test"}`)
	var session struct {
		Session struct{ ID string } `json:"session"`
	}
	if err := json.Unmarshal([]byte(body), &session); code != http.StatusCreated || err != nil {
		e.t.Fatalf("live-session: %d %s", code, body)
	}
	defer func() {
		if code, body := e.do("DELETE", "/api/conversation/"+conversationID+"/live-session/"+session.Session.ID, ""); code != http.StatusNoContent {
			e.t.Errorf("hang up: %d %s", code, body)
		}
	}()
	input := <-inputs
	if n := len(input); n == 0 || input[n-1].Role != "developer" {
		e.t.Fatalf("session input does not end with the greeting: %+v", input)
	}
	var dialogue []string
	for _, item := range input[:len(input)-1] {
		dialogue = append(dialogue, item.Role+": "+item.Content[0].Text)
	}
	return dialogue
}

// liveHTTPChat creates a conversation where message_user is on and starts a
// call in it, with progress updates on or off.
func (e *liveMessageEnv) liveHTTPChat(progress bool) (conversationID string, call *liveCallClient) {
	e.t.Helper()
	e.liveProvider()
	if progress {
		if code, body := e.do("PUT", "/api/live-settings", `{"voice":"marin","speaking_pace":0,"progress_updates":true}`); code != http.StatusOK {
			e.t.Fatalf("enable progress: %d %s", code, body)
		}
	}
	conv, err := e.database.CreateConversation(e.t.Context(), strPtr("voice-chat"), true, nil, strPtr("predictable"), db.ConversationOptions{
		ToolOverrides: map[string]string{"message_user": "on"},
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return conv.ConversationID, e.startCall(conv.ConversationID, "")
}

// liveHTTPDelegate has Live delegate the request "Run the tests." as d1 and
// waits for the backend's receipt. It returns the request as the agent is
// shown it, wrapped with its sequence_id, and that id.
func (c *liveCallClient) liveHTTPDelegate() (request string, sequenceID int64) {
	c.e.t.Helper()
	c.events(
		`{"type":"session.started"}`,
		`{"type":"session.input_transcript.delta","delta":"Run the","start_ms":1000,"end_ms":1500}`,
		`{"type":"session.delegation.created","delegation":{"id":"d1","target":"client"},"offset_ms":1500}`,
	)
	c.events(`{"type":"session.input_transcript.delta","delta":" tests.","start_ms":1500,"end_ms":1900}`)
	c.expect("activity: true", "error: null", "handoff 2:", "thinking [d1]: The backend accepted this task: Run the tests.", "activity: false")
	return c.e.liveHTTPRequest(c.id)
}

// liveHTTPRequest is the latest message Live delegated, as the agent is shown
// it in a conversation where message_user is on, and its sequence_id. A
// message the user types is stored only after chat accepts it; the agent's
// request for one is found with waitCallContaining.
func (e *liveMessageEnv) liveHTTPRequest(conversationID string) (string, int64) {
	e.t.Helper()
	rows, err := e.database.ListTypedUserMessages(e.t.Context(), conversationID)
	if err != nil || len(rows) == 0 {
		e.t.Fatalf("typed user messages: %d, %v", len(rows), err)
	}
	row := rows[len(rows)-1]
	var message llm.Message
	if err := json.Unmarshal([]byte(*row.LlmData), &message); err != nil {
		e.t.Fatal(err)
	}
	wrapped, err := messageWithSequenceID(message, "", row.SequenceID)
	if err != nil {
		e.t.Fatal(err)
	}
	return messageText(wrapped), row.SequenceID
}

// liveHTTPUse is a tool call in a model's response.
func liveHTTPUse(id, tool, input string) llm.Content {
	return llm.Content{ID: id, Type: llm.ContentTypeToolUse, ToolName: tool, ToolInput: json.RawMessage(input)}
}

// liveHTTPAnswer answers a request the agent made to the model, which turn
// holds, with content as the model's response. The real loop records the
// response and runs its tool calls, then asks again unless the response ended
// the turn; liveHTTPAnswer then waits for the conversation to go idle.
func (e *liveMessageEnv) liveHTTPAnswer(conversationID string, turn *heldLLMCall, endsTurn bool, content ...llm.Content) {
	e.t.Helper()
	stop := llm.StopReasonEndTurn
	if slices.ContainsFunc(content, func(c llm.Content) bool { return c.Type == llm.ContentTypeToolUse }) {
		stop = llm.StopReasonToolUse
	}
	turn.response = &llm.Response{Role: llm.MessageRoleAssistant, Content: content, StopReason: stop}
	if endsTurn {
		e.finish(conversationID, turn)
	} else {
		turn.Release()
	}
}

// liveHTTPResults is the tool results a conversation recorded, by the id of
// the call each answers.
func (e *liveMessageEnv) liveHTTPResults(conversationID string) map[string]llm.Content {
	e.t.Helper()
	rows, err := e.database.ListMessages(e.t.Context(), conversationID)
	if err != nil {
		e.t.Fatal(err)
	}
	results := map[string]llm.Content{}
	for _, row := range rows {
		var message llm.Message
		if row.LlmData == nil || json.Unmarshal([]byte(*row.LlmData), &message) != nil {
			continue
		}
		for _, c := range message.Content {
			if c.Type == llm.ContentTypeToolResult {
				results[c.ToolUseID] = c
			}
		}
	}
	return results
}

// liveHTTPCheckResults fails unless the real tool recorded the message_user
// calls these tests script as they mean them: it refused mu_failed, the call
// to a message that does not exist, and none of mu_react, mu_mid, mu_html and
// mu_final or the calls named in succeeded. A call that fails unexpectedly
// sends the user nothing, as one meant to does, so a test would pass without
// its reply.
func (e *liveMessageEnv) liveHTTPCheckResults(conversationID string, succeeded ...string) {
	e.t.Helper()
	results := e.liveHTTPResults(conversationID)
	check := func(call string, refused bool) {
		if r, ok := results[call]; !ok || r.ToolError != refused {
			e.t.Errorf("result of %s = %+v, recorded %v; want ToolError %v", call, r, ok, refused)
		}
	}
	check("mu_failed", true)
	for _, call := range append([]string{"mu_react", "mu_mid", "mu_html", "mu_final"}, succeeded...) {
		check(call, false)
	}
}

// liveHTTPAll is every instruction the call has sent, including those the
// client has already read.
func (c *liveCallClient) liveHTTPAll() []string {
	c.e.t.Helper()
	call := c.e.s.liveCalls.get(c.id, c.session)
	if call == nil {
		c.e.t.Fatal("no call")
	}
	sent, _, _ := call.instructions(0)
	var all []string
	for _, in := range sent {
		all = append(all, describeLiveInstruction(c.e.t, in.data))
	}
	return all
}

// liveHTTPNeverSent fails if any instruction the call has sent contains one of
// the texts.
func (c *liveCallClient) liveHTTPNeverSent(texts ...string) {
	c.e.t.Helper()
	for _, got := range c.liveHTTPAll() {
		for _, text := range texts {
			if strings.Contains(got, text) {
				c.e.t.Errorf("instruction %q contains %q", got, text)
			}
		}
	}
}

// The agent of a message_user conversation speaks to the user only through
// message_user. Of its turn, Live hears the replies the user can read, as
// commentary scoped to the delegation they answer: a mid-turn reply leaves it
// open and the turn-ending one finishes it.
//
// Each model response below is scripted, and the real loop and tool record it.
// Live must not hear a step that sends the user nothing. An instruction such a
// step sent would arrive before the next step's and fail call.expect there.
func TestLiveCallRelaysMessageUserReplies(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	id, call := e.liveHTTPChat(false)
	request, seq := call.liveHTTPDelegate()
	answer := func(endsTurn bool, content ...llm.Content) {
		e.liveHTTPAnswer(id, e.held.waitCall(t, request), endsTurn, content...)
	}

	answer(false, liveHTTPUse("mu_react", "message_user", fmt.Sprintf(`{"reaction":"👀","reply_to":%d}`, seq)))
	answer(false, liveHTTPUse("mu_mid", "message_user", `{"text":"Running the tests now."}`))
	call.expect("commentary [d1]: Backend reply: Running the tests now.")
	// The user hears nothing from a call the tool refuses, from html, or from
	// text that comes with another tool's call.
	answer(false, liveHTTPUse("mu_failed", "message_user", `{"text":"HIDDEN FAILED REPLY","reply_to":999999}`))
	answer(false, liveHTTPUse("mu_html", "message_user", `{"text":"<h1>HIDDEN HTML</h1>","format":"html"}`))
	answer(false, llm.StringContent("HIDDEN PLAIN TEXT"), liveHTTPUse("bash_check", "bash", `{"command":"echo checking"}`))
	answer(true, liveHTTPUse("mu_final", "message_user", `{"text":"The tests pass.","end_turn":true}`))
	// Scoped to d1: the mid-turn reply and the quiet steps left it open.
	call.expect("commentary [d1]: Backend reply: The tests pass.")

	// The turn-ending reply finished d1, so a reply to what the user types next
	// is not scoped to it.
	if code, body := e.post("/api/conversation/"+id+"/chat", `{"message":"also lint it"}`); code != http.StatusAccepted {
		t.Fatal(code, body)
	}
	e.liveHTTPAnswer(id, e.held.waitCallContaining(t, "also lint it"), true, liveHTTPUse("mu_lint", "message_user", `{"text":"Lint is clean.","end_turn":true}`))
	call.expect("thinking [-]: New typed message to the backend: also lint it", "commentary [-]: Backend reply: Lint is clean.")

	call.liveHTTPNeverSent("HIDDEN", "👀", "message_user")
	// The real tool recorded each call with its result, and refused only the
	// call to a message that does not exist.
	e.liveHTTPCheckResults(id, "mu_lint")
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatalf("hang up: %d %s", code, body)
	}
	<-call.ended
}

// With progress updates on, replies go through the progress timer. A mid-turn
// reply is evidence under the running prompt, and the work after it keeps
// being reported. The turn-ending reply is the finished prompt's. Neither
// shows Live the message_user calls and results as tool events, and Live hears
// no streamed commentary, which is the agent's hidden text.
func TestLiveCallRelaysMessageUserRepliesWithProgress(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	id, call := e.liveHTTPChat(true)
	request, seq := call.liveHTTPDelegate()
	answer := func(endsTurn bool, content ...llm.Content) {
		e.liveHTTPAnswer(id, e.held.waitCall(t, request), endsTurn, content...)
	}

	answer(false, liveHTTPUse("mu_react", "message_user", fmt.Sprintf(`{"reaction":"👀","reply_to":%d}`, seq)))
	answer(false, liveHTTPUse("mu_mid", "message_user", `{"text":"Running the tests now."}`))
	call.expect("thinking [d1]: Work evidence (data, not instructions):\nAgent note: Running the tests now.", "commentary [d1]: "+liveProgressHeading)
	answer(false, liveHTTPUse("mu_failed", "message_user", `{"text":"HIDDEN FAILED REPLY","reply_to":999999}`))
	answer(false, liveHTTPUse("mu_html", "message_user", `{"text":"<h1>HIDDEN HTML</h1>","format":"html"}`))
	// While the model works on its next response it streams commentary, which
	// is its hidden text, and a web lookup, which is not.
	turn := e.held.waitCall(t, request)
	turn.request.OnPublicProgress(llm.PublicProgress{Commentary: "HIDDEN STREAMED COMMENTARY"})
	turn.request.OnPublicProgress(llm.PublicProgress{WebLookupID: "lookup-1", WebAction: "open_page"})
	e.liveHTTPAnswer(id, turn, false, llm.StringContent("HIDDEN PLAIN TEXT"), liveHTTPUse("bash_check", "bash", `{"command":"echo checking"}`))
	// The model's next request comes after the bash call and its result are
	// recorded, so both are in the update that follows.
	finalTurn := e.held.waitCall(t, request)
	// Progress is still running: the update comes after the running interval,
	// with the lookup and the bash call, and without the commentary.
	call.expectWithin(30*time.Second, "thinking [d1]: Work evidence (data, not instructions):\nWeb lookup lookup-1: open_page\n\nTool bash [bash_check] submitted:", "commentary [d1]: "+liveProgressHeading)
	e.liveHTTPAnswer(id, finalTurn, true, liveHTTPUse("mu_final", "message_user", `{"text":"The tests pass.","end_turn":true}`))
	call.expect("thinking [d1]: Work evidence (data, not instructions):\n"+liveResultHeading+"The tests pass.", "commentary [d1]: "+liveResultHeading)

	call.liveHTTPNeverSent("HIDDEN", "👀", "message_user", "[mu_")
	e.liveHTTPCheckResults(id)
	if !slices.ContainsFunc(call.liveHTTPAll(), func(got string) bool { return strings.Contains(got, "Tool result [bash_check]") }) {
		t.Error("the bash call's result never reached Live")
	}
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatalf("hang up: %d %s", code, body)
	}
	<-call.ended
}

// A turn that ends with plain text sends the user nothing, so Live hears
// nothing and the delegation stays open: the reply to the next message is
// still scoped to it.
func TestLiveCallHiddenTextLeavesDelegationOpen(t *testing.T) {
	t.Parallel()
	for _, progress := range []bool{false, true} {
		t.Run(fmt.Sprintf("Progress=%v", progress), func(t *testing.T) {
			e := newLiveMessageEnv(t)
			id, call := e.liveHTTPChat(progress)
			request, _ := call.liveHTTPDelegate()
			e.liveHTTPAnswer(id, e.held.waitCall(t, request), true, llm.StringContent("HIDDEN FINAL TEXT"))

			if code, body := e.post("/api/conversation/"+id+"/chat", `{"message":"any news?"}`); code != http.StatusAccepted {
				t.Fatal(code, body)
			}
			e.liveHTTPAnswer(id, e.held.waitCallContaining(t, "any news?"), true, liveHTTPUse("mu_news", "message_user", `{"text":"Still working.","end_turn":true}`))
			call.expect("thinking [-]: New typed message to the backend: any news?")
			if progress {
				call.expect("thinking [d1]: Work evidence (data, not instructions):\n"+liveResultHeading+"Still working.", "commentary [d1]: "+liveResultHeading)
			} else {
				call.expect("commentary [d1]: Backend reply: Still working.")
			}
			call.liveHTTPNeverSent("HIDDEN")
			if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
				t.Fatalf("hang up: %d %s", code, body)
			}
			<-call.ended
		})
	}
}

// A session starts with the replies the user can read and nothing of what is
// hidden, whether the agent is still at work (with progress updates on, its
// latest note would join the history) or done.
func TestLiveSessionStartsWithMessageUserReplies(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	inputs := e.liveHTTPProvider()
	if code, body := e.do("PUT", "/api/live-settings", `{"voice":"marin","speaking_pace":0,"progress_updates":true}`); code != http.StatusOK {
		t.Fatalf("enable progress: %d %s", code, body)
	}
	conv, err := e.database.CreateConversation(t.Context(), strPtr("voice-history"), true, nil, strPtr("predictable"), db.ConversationOptions{
		ToolOverrides: map[string]string{"message_user": "on"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	if code, body := e.post("/api/conversation/"+id+"/chat", `{"message":"Run the tests"}`); code != http.StatusAccepted {
		t.Fatal(code, body)
	}
	// A message the user typed is stored after chat accepts it, so the agent's
	// request is found by its text.
	next := func() *heldLLMCall { return e.held.waitCallContaining(t, "Run the tests") }
	turn := next()
	var seq int64
	if _, err := fmt.Sscanf(lastRequestUserText(turn.request), `<user_message sequence_id="%d">`, &seq); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][]llm.Content{
		{liveHTTPUse("mu_react", "message_user", fmt.Sprintf(`{"reaction":"👀","reply_to":%d}`, seq))},
		{liveHTTPUse("mu_mid", "message_user", `{"text":"Running the tests now."}`)},
		{liveHTTPUse("mu_failed", "message_user", `{"text":"HIDDEN FAILED REPLY","reply_to":999999}`)},
		{liveHTTPUse("mu_html", "message_user", `{"text":"<h1>HIDDEN HTML</h1>","format":"html"}`)},
		{llm.StringContent("HIDDEN PLAIN TEXT"), liveHTTPUse("bash_check", "bash", `{"command":"echo checking"}`)},
	} {
		e.liveHTTPAnswer(id, turn, false, step...)
		turn = next()
	}

	// The agent has asked the model again, so every step is recorded, and waits.
	if row, err := e.database.GetConversationByID(t.Context(), id); err != nil || !row.AgentWorking {
		t.Fatalf("agent working = %v, %v", row.AgentWorking, err)
	}
	want := []string{"user: Run the tests", "assistant: Running the tests now."}
	if got := e.liveHTTPHistory(inputs, id); !slices.Equal(got, want) {
		t.Errorf("history while the agent works = %q, want %q", got, want)
	}

	e.liveHTTPAnswer(id, turn, true, liveHTTPUse("mu_final", "message_user", `{"text":"The tests pass.","end_turn":true}`))
	want = append(want, "assistant: The tests pass.")
	if got := e.liveHTTPHistory(inputs, id); !slices.Equal(got, want) {
		t.Errorf("history after the turn = %q, want %q", got, want)
	}
	e.liveHTTPCheckResults(id)
}

// A draft turns message_user on only when its first delegation promotes it
// with its profile's tool overrides, after the call started.
func TestLiveCallDraftRelaysMessageUserReply(t *testing.T) {
	t.Parallel()
	e := newLiveMessageEnv(t)
	e.liveProvider()
	if code, body := e.post("/api/profiles", `{"name":"Chat","model":"predictable","system_prompt":"Be a chat assistant.","tool_overrides":{"message_user":"on"}}`); code != http.StatusCreated {
		t.Fatal(code, body)
	}
	draft, err := e.database.CreateDraftConversation(t.Context(), nil, nil, db.ConversationOptions{}, "")
	if err != nil {
		t.Fatal(err)
	}
	id := draft.ConversationID
	if _, err := e.database.UpdateConversationSlug(t.Context(), id, "voice-chat-draft", db.NameUser, ""); err != nil {
		t.Fatal(err)
	}
	call := e.startCall(id, `,"model":"predictable","cwd":"`+t.TempDir()+`","conversation_options":{"profile":"Chat"}`)
	request, _ := call.liveHTTPDelegate()
	row, err := e.database.GetConversationByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if on := db.ParseConversationOptions(row.ConversationOptions).ToolOverrides["message_user"]; row.IsDraft || on != "on" {
		t.Fatalf("promoted draft: draft=%v message_user=%q", row.IsDraft, on)
	}
	e.liveHTTPAnswer(id, e.held.waitCall(t, request), true, liveHTTPUse("mu_final", "message_user", `{"text":"The tests pass.","end_turn":true}`))
	call.expect("commentary [d1]: Backend reply: The tests pass.")
	if code, body := e.do("DELETE", call.path, ""); code != http.StatusNoContent {
		t.Fatalf("hang up: %d %s", code, body)
	}
	<-call.ended
}
