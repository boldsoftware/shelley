package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/server/notifications"
)

// TestTurnEndReply checks that a conversation with a reply address posts
// there when it next awaits its user, at once, in place of its pushes
// (gateway, hooks, channels); that it does so once; and that the address is
// the one that came with the latest message the conversation took.
func TestTurnEndReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		defer stopActiveConversationLoops(s)
		s.hooksDir = t.TempDir()
		s.exeNotifyOnce.Do(func() { s.exeNotifyDetected = true })
		var mu sync.Mutex
		var sent []string // "POST <url> from <conversation>", or "notify"
		s.hookClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var body struct {
				Clear bool `json:"clear"`
			}
			if req.Body != nil {
				json.NewDecoder(req.Body).Decode(&body)
			}
			mu.Lock()
			if !body.Clear { // a new message clears the last push
				sent = append(sent, req.Method+" "+req.URL.String()+" from "+req.Header.Get(shelleyConversationIDHeader))
			}
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		})}
		s.notifDispatcher.Register(notificationChannelFunc(func(ctx context.Context, event notifications.Event) error {
			mu.Lock()
			sent = append(sent, "notify")
			mu.Unlock()
			return nil
		}))
		took := func() []string {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			got := sent
			sent = nil
			slices.Sort(got)
			return got
		}
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		post := func(path string, body any) *httptest.ResponseRecorder {
			raw, _ := json.Marshal(body)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(raw))))
			synctest.Wait()
			return w
		}
		send := func(cid, msg, replyID string, queue bool) {
			t.Helper()
			if w := post("/api/conversation/"+cid+"/chat", ChatRequest{Message: msg, Model: "predictable", ReplyID: replyID, Queue: queue}); w.Code != http.StatusAccepted {
				t.Fatalf("chat: %d %s", w.Code, w.Body)
			}
		}

		// A new conversation's prompt with a reply address: the reply goes
		// out as the turn ends, and nothing follows it.
		w := post("/api/conversations/new", NewConversationRequest{ChatRequest: ChatRequest{Message: "echo: one", Model: "predictable", ReplyID: "rpl1"}})
		var created struct {
			ConversationID string `json:"conversation_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ConversationID == "" {
			t.Fatalf("new conversation: %d %s", w.Code, w.Body)
		}
		cid := created.ConversationID
		if got, want := took(), []string{"POST " + exeNotifyGatewayURL + "reply/rpl1 from " + cid}; !slices.Equal(got, want) {
			t.Fatalf("at the turn end, sent %v, want %v", got, want)
		}
		time.Sleep(time.Minute)
		if got := took(); len(got) != 0 {
			t.Fatalf("after the reply, sent %v", got)
		}

		// The address is spent: the next turn end is the user's.
		send(cid, "echo: two", "", false)
		if got := took(); len(got) != 0 {
			t.Fatalf("pushed during grace: %v", got)
		}
		time.Sleep(turnSeenGrace)
		if got, want := took(), []string{"POST " + exeNotifyGatewayURL + " from " + cid, "notify"}; !slices.Equal(got, want) {
			t.Fatalf("with no reply address, sent %v, want %v", got, want)
		}

		// An address takes effect with its message. One that came with a
		// rejected request, or with a queued message cancelled before its
		// turn, leaves the turn end the user's.
		send(cid, "delay: 30", "", false)
		if w := post("/api/conversation/"+cid+"/chat", ChatRequest{Message: "/btw", Model: "predictable", ReplyID: "rplbad"}); w.Code != http.StatusBadRequest {
			t.Fatalf("/btw without a question: %d", w.Code)
		}
		send(cid, "echo: never", "rplcancelled", true)
		if w := post("/api/conversation/"+cid+"/cancel-queued", nil); w.Code/100 != 2 {
			t.Fatalf("cancel-queued: %d %s", w.Code, w.Body)
		}
		time.Sleep(time.Minute)
		if got, want := took(), []string{"POST " + exeNotifyGatewayURL + " from " + cid, "notify"}; !slices.Equal(got, want) {
			t.Fatalf("with no address in effect, sent %v, want %v", got, want)
		}

		// A queued prompt's address replaces one not yet used, and the
		// turn end before the queued turn is not announced.
		send(cid, "delay: 30", "rplold", false)
		send(cid, "echo: three", "rpl2", true)
		time.Sleep(time.Minute)
		if got, want := took(), []string{"POST " + exeNotifyGatewayURL + "reply/rpl2 from " + cid}; !slices.Equal(got, want) {
			t.Fatalf("with a newer reply address, sent %v, want %v", got, want)
		}

		// A reply address is an ID, not a path.
		conv, err := s.db.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"../x", "a/b", "a?b", strings.Repeat("a", 65)} {
			if w := post("/api/conversation/"+conv.ConversationID+"/chat", ChatRequest{Message: "echo: no", Model: "predictable", ReplyID: bad}); w.Code != http.StatusBadRequest {
				t.Errorf("reply_id %q: %d, want 400", bad, w.Code)
			}
		}
	})
}
