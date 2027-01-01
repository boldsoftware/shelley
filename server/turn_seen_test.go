package server

import (
	"context"
	"encoding/json"
	"fmt"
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

// TestTurnSeen checks that a turn end's pushes (gateway, hooks, channels) wait turnSeenGrace for a
// client to see the turn end, are skipped if one does, go out otherwise,
// and that seeing the conversation later, or sending a message in it, clears
// them at the gateway.
func TestTurnSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		defer stopActiveConversationLoops(s)
		s.hooksDir = t.TempDir()
		s.exeNotifyOnce.Do(func() { s.exeNotifyDetected = true })
		const hookURL = "http://hook.int.exe.xyz/"
		var mu sync.Mutex
		var sent []string // "push <url>" or "clear"
		s.hookClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Errorf("decode hook request: %v", err)
			}
			mu.Lock()
			if body["thread_id"] != "shelley/"+req.Header.Get(shelleyConversationIDHeader) {
				t.Errorf("thread = %v", body["thread_id"])
			}
			if body["clear"] == true {
				sent = append(sent, "clear")
			} else {
				sent = append(sent, "push "+req.URL.String())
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
			return got
		}
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		post := func(path, body string) int {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
			return w.Code
		}

		conv, err := s.db.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{
			EndOfTurnHooks: []db.ConversationHook{{URL: hookURL}},
		})
		if err != nil {
			t.Fatal(err)
		}
		cid := conv.ConversationID
		chat := func(msg string) int64 {
			body, _ := json.Marshal(ChatRequest{Message: msg, Model: "predictable"})
			if code := post("/api/conversation/"+cid+"/chat", string(body)); code != http.StatusAccepted {
				t.Fatalf("chat: %d", code)
			}
			synctest.Wait()
			if s.IsAgentWorking(cid) {
				t.Fatal("turn did not end")
			}
			seq, err := s.db.GetMaxSequenceID(t.Context(), cid)
			if err != nil {
				t.Fatal(err)
			}
			return seq
		}
		seen := func(seq int64) {
			t.Helper()
			if code := post("/api/conversation/"+cid+"/seen", fmt.Sprintf(`{"sequence_id":%d}`, seq)); code != http.StatusNoContent {
				t.Fatalf("seen: %d", code)
			}
		}
		samePushes := func(got []string) bool {
			got = slices.Clone(got)
			slices.Sort(got)
			return slices.Equal(got, []string{"notify", "push " + hookURL, "push " + exeNotifyGatewayURL})
		}

		// Seen within the grace period: nothing goes out.
		seq := chat("echo: one")
		time.Sleep(turnSeenGrace - time.Second)
		if got := took(); len(got) != 0 {
			t.Fatalf("pushed during grace: %v", got)
		}
		seen(seq)
		time.Sleep(time.Minute)
		if got := took(); len(got) != 0 {
			t.Fatalf("pushed a seen turn end: %v", got)
		}

		// Unseen, or seen only up to before the turn end: pushed after the
		// grace period. Seeing it then clears the push, once.
		seq = chat("echo: two")
		seen(seq - 1)
		time.Sleep(turnSeenGrace - time.Nanosecond)
		if got := took(); len(got) != 0 {
			t.Fatalf("pushed early: %v", got)
		}
		time.Sleep(time.Nanosecond)
		if got := took(); !samePushes(got) {
			t.Fatalf("pushes = %v", got)
		}
		seen(seq - 1)
		if got := took(); len(got) != 0 {
			t.Fatalf("cleared by an earlier seen: %v", got)
		}
		seen(seq)
		seen(seq)
		if got := took(); len(got) != 1 || got[0] != "clear" {
			t.Fatalf("seen after push = %v", got)
		}

		// A message during the grace period drops the held turn end; the
		// next turn's goes out, and the next message clears it.
		chat("echo: three")
		chat("echo: four")
		time.Sleep(turnSeenGrace)
		if got := took(); !samePushes(got) {
			t.Fatalf("pushes = %v", got)
		}
		chat("echo: five")
		if got := took(); len(got) != 1 || got[0] != "clear" {
			t.Fatalf("message after push = %v", got)
		}
		time.Sleep(turnSeenGrace)
		took()

		for _, body := range []string{``, `{}`, `{"sequence_id":0}`, `{"sequence_id":1,"x":1}`, `{"sequence_id":1}{}`} {
			if code := post("/api/conversation/"+cid+"/seen", body); code != http.StatusBadRequest {
				t.Errorf("seen %q: %d", body, code)
			}
		}
	})
}

// TestTurnSeenWhilePreparingPushes checks that a turn end seen while its
// pushes are being prepared is neither sent nor marked as pushed.
func TestTurnSeenWhilePreparingPushes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		owed := &owedTurnEnd{}
		s.owedTurnEnds["c"] = owed
		prepared := false
		s.holdTurnEnd("c", 5, owed, true, func() func() {
			prepared = true
			s.seeTurnEnd("c", 5)
			return func() { t.Error("pushed a seen turn end") }
		})
		time.Sleep(turnSeenGrace)
		synctest.Wait()
		if !prepared {
			t.Error("pushes were not prepared")
		}
		if _, ok := s.exePushed["c"]; ok {
			t.Error("marked a seen turn end as pushed")
		}
	})
}

// TestDeleteDropsHeldPushes checks that deleting a conversation drops the
// pushes held for its turn end.
func TestDeleteDropsHeldPushes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		conv, err := s.db.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		owed := &owedTurnEnd{}
		s.owedTurnEnds[conv.ConversationID] = owed
		s.holdTurnEnd(conv.ConversationID, 5, owed, true, func() func() {
			t.Error("prepared a deleted conversation's pushes")
			return nil
		})
		if err := s.deleteConversation(t.Context(), conv.ConversationID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(turnSeenGrace)
		synctest.Wait()
	})
}

// TestHeldPushesUseCurrentName checks that a conversation renamed while its
// turn end's pushes are held is pushed under its new name.
func TestHeldPushesUseCurrentName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		defer stopActiveConversationLoops(s)
		s.hooksDir = t.TempDir()
		s.exeNotifyOnce.Do(func() { s.exeNotifyDetected = true })
		type push struct {
			Title string            `json:"title"`
			Data  map[string]string `json:"data"`
		}
		pushes := make(chan push, 10)
		s.hookClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var p push
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
				t.Errorf("decode push: %v", err)
			}
			pushes <- p
			return testHTTPResponse(http.StatusOK, `{}`), nil
		})}
		events := make(chan notifications.Event, 10)
		s.notifDispatcher.Register(notificationChannelFunc(func(ctx context.Context, event notifications.Event) error {
			events <- event
			return nil
		}))
		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		post := func(path, body string, want int) {
			t.Helper()
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
			if w.Code != want {
				t.Fatalf("POST %s: %d %s", path, w.Code, w.Body)
			}
		}

		oldName := "old-name"
		conv, err := s.db.CreateConversation(t.Context(), &oldName, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/conversation/" + conv.ConversationID
		post(path+"/chat", `{"message":"echo: hi","model":"predictable"}`, http.StatusAccepted)
		synctest.Wait()
		if s.IsAgentWorking(conv.ConversationID) {
			t.Fatal("turn did not end")
		}
		if len(pushes) != 0 || len(events) != 0 {
			t.Fatal("pushed before the rename")
		}
		post(path+"/rename", `{"slug":"new-name"}`, http.StatusOK)
		time.Sleep(turnSeenGrace)
		synctest.Wait()

		if len(pushes) != 1 || len(events) != 1 {
			t.Fatalf("%d pushes and %d events, want 1 of each", len(pushes), len(events))
		}
		wantURL := s.conversationURL("new-name")
		p := <-pushes
		if p.Title != "new-name" || p.Data["conversation_title"] != "new-name" || p.Data["conversation_url"] != wantURL {
			t.Errorf("push = %+v, want new-name at %s", p, wantURL)
		}
		payload := (<-events).Payload.(notifications.AgentDonePayload)
		if payload.ConversationTitle != "new-name" || payload.ConversationURL != wantURL {
			t.Errorf("event = %+v, want new-name at %s", payload, wantURL)
		}
	})
}
