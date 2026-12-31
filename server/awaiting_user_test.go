package server

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/predictable"
	"shelley.exe.dev/models"
)

type awaitingTestService struct {
	llm.Service
	request *llm.Request
}

func (s *awaitingTestService) Do(_ context.Context, req *llm.Request) (*llm.Response, error) {
	s.request = req
	return &llm.Response{Content: llm.TextContent("USER")}, nil
}

func TestAwaitingUserCompactWorkhorse(t *testing.T) {
	h := newAwaitingUserHarness(t, false)
	defer stopActiveConversationLoops(h.server)
	h.convID = seedConversation(t, h.db, 2)
	workhorse := &awaitingTestService{Service: predictable.NewService()}
	registry, err := models.NewManager(&models.Config{Models: []models.Built{
		{ID: "gpt-6-sol", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
		{ID: "gpt-6-luna", Provider: models.ProviderOpenAI, Service: workhorse},
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.server.llmManager = registry
	h.server.predictableOnly = false
	if err := h.db.QueriesTx(t.Context(), func(q *generated.Queries) error {
		return q.InsertBackgroundJob(t.Context(), generated.InsertBackgroundJobParams{JobID: "job", ConversationID: h.convID, StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	cm := &ConversationManager{server: h.server, conversationID: h.convID, db: h.db, logger: h.server.logger}
	req := &llm.Request{Messages: []llm.Message{
		llm.UserStringMessage("omit" + strings.Repeat("界", 450)),
		{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeToolResult, Text: "omit"}}},
		{Role: llm.MessageRoleAssistant, Content: llm.TextContent("omit" + strings.Repeat("a", 1200))},
	}, Tools: []*llm.Tool{{}}}
	got, err := cm.requestAfterTurn(t.Context(), 2, "gpt-6-sol", nil, req)
	if err != nil || got != db.AwaitingUser {
		t.Fatalf("got %q, %v", got, err)
	}
	r := workhorse.request
	if r == nil || len(r.Messages) != 1 || len(r.Tools) != 0 || r.ThinkingLevel != llm.ThinkingLevelOff {
		t.Fatalf("unexpected workhorse request: %+v", r)
	}
	text := r.Messages[0].Content[0].Text
	if !strings.Contains(text, `"new_pending":1`) {
		t.Fatalf("missing recent job: %s", text)
	}
	if strings.Contains(text, "omit") || !strings.Contains(text, strings.Repeat("界", 450)) || !strings.Contains(text, strings.Repeat("a", 1200)) {
		t.Fatalf("unexpected excerpt: %s", text)
	}
}

// newAwaitingUserHarness turns awaiting-user judgments on, and next prompt
// suggestions too if suggest.
func newAwaitingUserHarness(t *testing.T, suggest bool) *TestHarness {
	t.Helper()
	h := newSuggestionHarness(t, suggest)
	if err := h.db.DeleteFeatureFlagOverride(t.Context(), FlagAwaitingUser.Name); err != nil {
		t.Fatal(err)
	}
	return h
}

// awaiting returns the verdict that holds for the conversation:
// db.AwaitingUser, db.AwaitingWork, or "".
func awaiting(t *testing.T, h *TestHarness) string {
	t.Helper()
	awaiting, err := h.db.Awaiting(t.Context(), h.convID)
	if err != nil {
		t.Fatal(err)
	}
	return awaiting
}

// askedFor counts the turn-end requests that asked for exactly ask.
func askedFor(h *TestHarness, ask turnEndAsk) int {
	n := 0
	for _, req := range turnEndRequests(h) {
		if req.Messages[len(req.Messages)-1].Content[0].Text == turnEndPrompt(ask) {
			n++
		}
	}
	return n
}

// Each turn's end gets a judgment of whether the conversation now waits on
// the user, which holds until the next turn starts.
func TestAwaitingUserJudgedAfterEachTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAwaitingUserHarness(t, false)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil", "")
		synctest.Wait()
		if got := awaiting(t, h); got != db.AwaitingUser {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingUser)
		}
		if n := askedFor(h, turnEndAsk{awaitingUser: true}); n != 1 {
			t.Fatalf("awaiting-user requests = %d, want 1", n)
		}
		if n := usageMarkers(t, h, awaitingUserPurpose); n != 1 {
			t.Fatalf("awaiting-user usage markers = %d, want 1", n)
		}
		// The record is the marker's turn_end alone: shipped apps show the
		// user_data of a row without llm_data as its text.
		messages, err := h.db.ListMessages(t.Context(), h.convID)
		if err != nil {
			t.Fatal(err)
		}
		marker := toAPIMessages(messages)[len(messages)-1]
		if want := (db.TurnEnd{SequenceID: lastTurnEnd(t, h), Awaiting: db.AwaitingUser}); marker.TurnEnd == nil || *marker.TurnEnd != want {
			t.Fatalf("the last message's turn_end = %+v, want %+v", marker.TurnEnd, want)
		}
		if marker.Type != string(db.MessageTypeSlug) || marker.UserData != nil || marker.LlmData != nil {
			t.Fatalf("the marker is a %s with user_data %v and llm_data %v, want a slug with neither", marker.Type, marker.UserData, marker.LlmData)
		}

		h.Chat("echo: compiling (still working)")
		synctest.Wait()
		if got := awaiting(t, h); got != db.AwaitingWork {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingWork)
		}

		h.llm.SetResponseDelay(10 * time.Second)
		h.Chat("echo: prune the rosemary")
		synctest.Wait()
		if got := awaiting(t, h); got != "" {
			t.Fatalf("awaiting = %q during a turn, want %q", got, "")
		}
		<-time.After(time.Minute)
		synctest.Wait()
		if got := awaiting(t, h); got != db.AwaitingUser {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingUser)
		}
	})
}

func TestAwaitingUserNeedsFlag(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newSuggestionHarness(t, false)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil", "")
		synctest.Wait()
		if got := awaiting(t, h); got != "" {
			t.Fatalf("awaiting = %q with the flag off, want %q", got, "")
		}
		if n := len(turnEndRequests(h)); n != 0 {
			t.Fatalf("turn-end requests = %d with the flag off, want 0", n)
		}
	})
}

// With suggestions on, one request asks for both.
func TestAwaitingUserJoinsSuggestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAwaitingUserHarness(t, true)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil", "")
		synctest.Wait()
		if n := askedFor(h, turnEndAsk{awaitingUser: true, suggestion: true}); n != 1 {
			t.Fatalf("joint requests = %d, want 1", n)
		}
		if n := len(turnEndRequests(h)); n != 1 {
			t.Fatalf("turn-end requests = %d, want 1", n)
		}
		if got := awaiting(t, h); got != db.AwaitingUser {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingUser)
		}
		if text, _ := suggestionState(t, h); text != "echo: More about water the basil" {
			t.Fatalf("suggestion = %q", text)
		}
		if n := usageMarkers(t, h, nextPromptSuggestionPurpose); n != 1 {
			t.Fatalf("suggestion usage markers = %d, want 1", n)
		}
	})
}

// Work still running is when the judgment matters most, though the composer
// offers no suggestion then.
func TestAwaitingUserAskedWhileWorkRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAwaitingUserHarness(t, true)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil", "")
		synctest.Wait()
		if err := h.db.QueriesTx(t.Context(), func(q *generated.Queries) error {
			return q.InsertBackgroundJob(t.Context(), generated.InsertBackgroundJobParams{JobID: "job", ConversationID: h.convID, StartedAt: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		h.Chat("echo: compiling (still working)")
		synctest.Wait()
		if n := askedFor(h, turnEndAsk{awaitingUser: true}); n != 1 {
			t.Fatalf("awaiting-user-only requests = %d, want 1", n)
		}
		if got := awaiting(t, h); got != db.AwaitingWork {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingWork)
		}
	})
}

// A request that brings no verdict is made again, a few times.
func TestAwaitingUserAskedAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAwaitingUserHarness(t, true)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil (no verdict at first)", "")
		<-time.After(time.Minute)
		synctest.Wait()
		if got := awaiting(t, h); got != db.AwaitingUser {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingUser)
		}
		if n := len(turnEndRequests(h)); n != 2 {
			t.Fatalf("turn-end requests = %d, want 2", n)
		}
		// One marker holds what both requests cost.
		if n := usageMarkers(t, h, nextPromptSuggestionPurpose); n != 1 {
			t.Fatalf("usage markers = %d, want 1", n)
		}
		messages := listMessages(t, h.db, h.convID)
		if usage := *messages[len(messages)-1].OtherUsageData; strings.Count(usage, `"purpose"`) != 2 {
			t.Fatalf("the marker's usage = %s, want two requests'", usage)
		}

		// With no verdict to be had, the last request's suggestion stands.
		h.Chat("echo: prune the rosemary (no verdict)")
		<-time.After(time.Minute)
		synctest.Wait()
		if got := awaiting(t, h); got != "" {
			t.Fatalf("awaiting = %q, want none", got)
		}
		if n := len(turnEndRequests(h)); n != 2+turnEndAttempts {
			t.Fatalf("turn-end requests = %d, want %d", n, 2+turnEndAttempts)
		}
		if text, _ := suggestionState(t, h); text != "echo: More about prune the rosemary (no verdict)" {
			t.Fatalf("suggestion = %q", text)
		}
	})
}

func TestParseAwaiting(t *testing.T) {
	for _, tc := range []struct {
		text string
		want string // "" for an error
	}{
		{`{"awaiting_user": true}`, db.AwaitingUser},
		{"```json\n{\"awaiting_user\": false, \"suggestion\": null}\n```", db.AwaitingWork},
		{`{"suggestion": null}`, ""},
		{`{"awaiting_user": "yes"}`, ""},
		{`not json`, ""},
		{``, ""},
	} {
		got, err := parseAwaiting(&llm.Response{Content: []llm.Content{{Type: llm.ContentTypeText, Text: tc.text}}})
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("parseAwaiting(%q) = %q (%v), want %q", tc.text, got, err, tc.want)
		}
	}
}

// An idle compaction is the server's turn: the conversation waits on its
// user as much after it as before.
func TestAwaitingUserSurvivesIdleCompaction(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h, _ := newIdleCompactionHarness(t)
		defer stopActiveConversationLoops(h.server)
		before := lastTurnEnd(t, h)
		if _, err := h.db.RecordTurnEnd(t.Context(), h.convID, db.TurnEnd{SequenceID: before, Awaiting: db.AwaitingWork}); err != nil {
			t.Fatal(err)
		}
		<-time.After(3 * time.Minute)
		synctest.Wait()
		requireIdleCompactions(t, h, 1)
		if after := lastTurnEnd(t, h); after == before {
			t.Fatal("the idle compaction ended no turn")
		}
		if got := awaiting(t, h); got != db.AwaitingWork {
			t.Fatalf("awaiting = %q after idle compaction, want %q", got, db.AwaitingWork)
		}
	})
}
