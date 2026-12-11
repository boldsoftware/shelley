package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/server/notifications"
)

type notificationChannelFunc func(context.Context, notifications.Event) error

func (f notificationChannelFunc) Name() string { return "test" }
func (f notificationChannelFunc) Send(ctx context.Context, event notifications.Event) error {
	return f(ctx, event)
}

func TestNotificationDeliveryDoesNotDelayCompletion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, database, _ := newTestServer(t)
		started := make(chan notifications.Event, 1)
		release := make(chan struct{})
		defer close(release)
		s.RegisterNotificationChannel(notificationChannelFunc(func(_ context.Context, event notifications.Event) error {
			started <- event
			<-release
			return nil
		}))
		conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.CreateMessage(t.Context(), db.CreateMessageParams{
			ConversationID: conv.ConversationID,
			Type:           db.MessageTypeAgent,
			LLMData:        llm.Message{Role: llm.MessageRoleAssistant, Content: llm.TextContent("finished"), EndOfTurn: true},
		}); err != nil {
			t.Fatal(err)
		}
		next := s.streamPub.Subscribe(t.Context(), -1)
		published := make(chan struct{})
		go func() {
			s.publishConversationState(ConversationState{ConversationID: conv.ConversationID, Model: "predictable"})
			close(published)
		}()
		synctest.Wait()
		select {
		case <-published:
		default:
			t.Fatal("completion blocked on notification delivery")
		}
		stream, ok := next()
		if !ok || stream.NotificationEvent == nil || stream.NotificationEvent.ConversationID != conv.ConversationID || stream.NotificationEvent.SequenceID != 1 ||
			stream.ConversationState == nil || stream.ConversationState.Working {
			t.Fatalf("completion event = %+v, ok=%v", stream, ok)
		}
		time.Sleep(turnSeenGrace) // unseen
		synctest.Wait()
		select {
		case event := <-started:
			payload := event.Payload.(notifications.AgentDonePayload)
			if event.ConversationID != conv.ConversationID || payload.FinalResponse != "finished" || payload.Model != "predictable" {
				t.Fatalf("delivered event = %+v", event)
			}
		default:
			t.Fatal("notification delivery never started")
		}
	})
}

// TestSubagentNoExternalNotification checks that a subagent's turn end does
// not reach the notification channels (email/Discord/ntfy), while a regular
// conversation's does once turnSeenGrace passes unseen.
func TestSubagentNoExternalNotification(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, database, _ := newTestServer(t)
		defer stopActiveConversationLoops(s)
		var mu sync.Mutex
		var notified []string
		s.RegisterNotificationChannel(notificationChannelFunc(func(_ context.Context, event notifications.Event) error {
			mu.Lock()
			defer mu.Unlock()
			notified = append(notified, event.ConversationID)
			return nil
		}))
		took := func() []string {
			time.Sleep(turnSeenGrace)
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			got := notified
			notified = nil
			return got
		}

		parent, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sub, err := database.CreateSubagentConversation(t.Context(), "sub-worker", parent.ConversationID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewSubagentRunner(s).RunSubagent(t.Context(), sub.ConversationID, "Test prompt", "predictable", ""); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if s.IsAgentWorking(sub.ConversationID) {
			t.Fatal("subagent did not finish")
		}
		if got := took(); len(got) != 0 {
			t.Fatalf("notified %v after subagent turn, want none", got)
		}

		mux := http.NewServeMux()
		s.RegisterRoutes(mux)
		w := httptest.NewRecorder()
		body, _ := json.Marshal(ChatRequest{Message: "hello", Model: "predictable"})
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/conversation/"+parent.ConversationID+"/chat", bytes.NewReader(body)))
		if w.Code != http.StatusAccepted {
			t.Fatalf("chat: %d", w.Code)
		}
		synctest.Wait()
		if s.IsAgentWorking(parent.ConversationID) {
			t.Fatal("parent did not finish")
		}
		if got := took(); !slices.Equal(got, []string{parent.ConversationID}) {
			t.Fatalf("notified %v after parent turn, want [%s]", got, parent.ConversationID)
		}
	})
}
