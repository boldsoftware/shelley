package server

import (
	"context"
	"errors"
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
	respond func() (*llm.Response, error)
}

func (s *awaitingTestService) Do(_ context.Context, req *llm.Request) (*llm.Response, error) {
	s.request = req
	if s.respond != nil {
		return s.respond()
	}
	return &llm.Response{Content: llm.TextContent(`{"awaiting_user":true}`)}, nil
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

func TestAwaitingUserCarriesInputWithoutVerdict(t *testing.T) {
	for _, mode := range []string{"no workhorse", "provider error", "invalid replies"} {
		t.Run(mode, func(t *testing.T) {
			h := newAwaitingUserHarness(t, false)
			defer stopActiveConversationLoops(h.server)
			ctx := t.Context()
			h.convID = seedConversation(t, h.db, 1)
			addTurn := func() int64 {
				t.Helper()
				m, err := h.db.CreateMessage(ctx, db.CreateMessageParams{
					ConversationID: h.convID, Type: db.MessageTypeAgent, MarkAgentDone: true,
					LLMData: llm.Message{Role: llm.MessageRoleAssistant, EndOfTurn: true},
				})
				if err != nil {
					t.Fatal(err)
				}
				return m.SequenceID
			}
			blocked := addTurn()
			if _, err := h.db.RecordTurnEndReply(ctx, h.convID, blocked, db.TurnEndReply{
				Awaiting: db.AwaitingUser, WaitDetails: &db.WaitDetails{InputKind: "blocked", InputAction: "Choose a region"},
			}); err != nil {
				t.Fatal(err)
			}
			dismiss := func() {
				t.Helper()
				if marker, err := h.db.SetInputDismissed(ctx, h.convID, blocked, true); err != nil || marker == nil {
					t.Fatalf("dismiss input: changed=%v, err=%v", marker != nil, err)
				}
			}
			if err := h.db.QueriesTx(ctx, func(q *generated.Queries) error {
				return q.InsertBackgroundJob(ctx, generated.InsertBackgroundJobParams{JobID: "still-running", ConversationID: h.convID, StartedAt: time.Now()})
			}); err != nil {
				t.Fatal(err)
			}
			endSeq := addTurn()
			s := h.server
			service := &awaitingTestService{Service: predictable.NewService()}
			wantAwaiting, wantEvents := "", 0
			switch mode {
			case "no workhorse":
				registry, err := models.NewManager(&models.Config{Models: []models.Built{
					{ID: "gpt-6-sol", Provider: models.ProviderOpenAI, Service: service},
				}})
				if err != nil {
					t.Fatal(err)
				}
				s.llmManager, s.predictableOnly = registry, false
				wantAwaiting, wantEvents = db.AwaitingUser, 1
			case "provider error":
				service.respond = func() (*llm.Response, error) {
					dismiss() // The request already loaded its snapshot.
					return nil, errors.New("workhorse unavailable")
				}
			case "invalid replies":
				dismiss()
				service.respond = func() (*llm.Response, error) {
					return &llm.Response{Content: llm.TextContent(`{}`)}, nil
				}
			}
			recorder := recordTurnEnds(t, s)
			s.mu.Lock()
			s.judgingTurnEnds[h.convID] = endSeq
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: h.convID, Model: "predictable"})
			cm := &ConversationManager{server: s, conversationID: h.convID, db: h.db, logger: s.logger}
			got, err := cm.requestAfterTurn(ctx, endSeq, "gpt-6-sol", service, &llm.Request{})
			if got != wantAwaiting || (err != nil) != (mode == "no workhorse") {
				t.Fatalf("judgment = %q, %v; want %q", got, err, wantAwaiting)
			}
			end, err := h.db.CurrentTurnEnd(ctx, h.convID)
			details := end.WaitDetails
			if err != nil || end.SequenceID != endSeq || end.Awaiting != wantAwaiting || details == nil ||
				details.InputSequenceID != blocked || details.InputAction != "Choose a region" || details.InputDismissed != (mode != "no workhorse") {
				t.Fatalf("current turn = %+v (%+v), %v", end, details, err)
			}
			s.turnEndJudged(h.convID, endSeq, got)
			if n := recorder.count(); n != wantEvents {
				t.Fatalf("announced %d times with work running, want %d", n, wantEvents)
			}
		})
	}
}

func TestAwaitingUserCarriesInputAfterTurnError(t *testing.T) {
	for _, mode := range []string{"background", "dismissed background", "user reply"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newAwaitingUserHarness(t, false)
				defer stopActiveConversationLoops(h.server)
				h.NewConversation("echo: Where should I deploy?\nInput needed: Choose a region", "")
				synctest.Wait()
				ctx := t.Context()
				blocked, err := h.db.CurrentTurnEnd(ctx, h.convID)
				if err != nil || blocked.Awaiting != db.AwaitingUser || blocked.WaitDetails == nil ||
					blocked.WaitDetails.InputAction != "Choose a region" {
					t.Fatalf("missing original blocker: %+v, %v", blocked, err)
				}
				dismissed := mode == "dismissed background"
				if dismissed {
					if marker, err := h.db.SetInputDismissed(ctx, h.convID, blocked.SequenceID, true); err != nil || marker == nil {
						t.Fatalf("dismiss input: changed=%v, err=%v", marker != nil, err)
					}
				}

				startCtx := ctx
				if mode != "user reply" {
					startCtx = contextWithTurnUserData(ctx, backgroundJobUserData{BackgroundJobID: "job", Text: "job finished"})
				}
				if _, err := h.server.recordTurnStartMessage(startCtx, h.convID, llm.UserStringMessage("next turn"), llm.Usage{}, nil); err != nil {
					t.Fatal(err)
				}
				if err := h.server.recordMessage(ctx, h.convID, llm.Message{
					Role: llm.MessageRoleAssistant, Content: llm.TextContent("provider failed"),
					ErrorType: llm.ErrorTypeLLMRequest, EndOfTurn: true,
				}, "", llm.Usage{}, nil); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()

				var errorSeq int64
				for _, row := range listMessages(t, h.db, h.convID) {
					if row.Type == string(db.MessageTypeError) {
						errorSeq = row.SequenceID
					}
				}
				if errorSeq <= blocked.SequenceID {
					t.Fatalf("missing terminal error after %d: %d", blocked.SequenceID, errorSeq)
				}
				end, err := h.db.CurrentTurnEnd(ctx, h.convID)
				if err != nil {
					t.Fatal(err)
				}
				if mode == "user reply" {
					if end.SequenceID != 0 {
						t.Fatalf("carried a question after a real reply: %+v", end)
					}
					return
				}
				wantAwaiting := db.AwaitingUser
				if dismissed {
					wantAwaiting = ""
				}
				d := end.WaitDetails
				if end.SequenceID != errorSeq || end.Awaiting != wantAwaiting || d == nil ||
					d.InputSequenceID != blocked.SequenceID || d.InputAction != "Choose a region" || d.InputDismissed != dismissed {
					t.Fatalf("current turn = %+v (%+v); want error %d carrying %d, awaiting=%q dismissed=%v",
						end, d, errorSeq, blocked.SequenceID, wantAwaiting, dismissed)
				}
			})
		})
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
		got, _, err := parseAwaiting(&llm.Response{Content: []llm.Content{{Type: llm.ContentTypeText, Text: tc.text}}}, nil)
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

func TestParseAwaitingParallelInput(t *testing.T) {
	resp := &llm.Response{Content: []llm.Content{{Type: llm.ContentTypeText, Text: `{"awaiting_user":true,"input_kind":"blocked","input_action":"Choose a region","waiting_on":["Tests","Backup"]}`}}}
	got, details, err := parseAwaiting(resp, nil)
	if err != nil || got != db.AwaitingUser || details == nil || details.InputAction != "Choose a region" || len(details.WaitingOn) != 2 {
		t.Fatalf("got %q %+v %v", got, details, err)
	}
}

func TestParseAwaitingCarriedInputKeepsModelVerdict(t *testing.T) {
	resp := &llm.Response{Content: []llm.Content{{Type: llm.ContentTypeText, Text: `{"awaiting_user":false,"previous_input_resolved":false,"waiting_on":["Tests"]}`}}}
	previous := &db.WaitDetails{InputSequenceID: 12, InputKind: "blocked", InputAction: "Choose a region", InputDismissed: true}
	got, details, err := parseAwaiting(resp, previous)
	if err != nil || got != db.AwaitingWork || details == nil || details.InputSequenceID != 12 || !details.InputDismissed || len(details.WaitingOn) != 1 {
		t.Fatalf("got %q %+v %v; want model's work verdict and the carried input", got, details, err)
	}
}
