package db

import (
	"testing"

	"shelley.exe.dev/llm"
)

func TestInputVerdictSurvivesUnjudgedTurnsAndTracksDismissal(t *testing.T) {
	database := setupTestDB(t)
	defer database.Close()
	ctx := t.Context()
	conv, err := database.CreateConversation(ctx, nil, true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	add := func(p CreateMessageParams) int64 {
		t.Helper()
		p.ConversationID = id
		if p.MarkAgentDone {
			p.LLMData = &llm.Message{EndOfTurn: true}
		}
		m, err := database.CreateMessage(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return m.SequenceID
	}
	judge := func(seq int64, awaiting string, details *WaitDetails) {
		t.Helper()
		if _, err := database.RecordTurnEndReply(ctx, id, seq, TurnEndReply{Awaiting: awaiting, WaitDetails: details}); err != nil {
			t.Fatal(err)
		}
	}
	previous := func(seq, wantInput int64, wantDismissed bool) *WaitDetails {
		t.Helper()
		d, err := database.PreviousInput(ctx, id, seq)
		if err != nil || (wantInput == 0 && d != nil) || (wantInput != 0 && (d == nil || d.InputSequenceID != wantInput || d.InputDismissed != wantDismissed)) {
			t.Fatalf("previous input at %d = %+v, %v, want input %d dismissed=%v", seq, d, err, wantInput, wantDismissed)
		}
		return d
	}
	dismiss := func(seq int64, dismissed, wantChange bool) {
		t.Helper()
		m, err := database.SetInputDismissed(ctx, id, seq, dismissed)
		if err != nil || (m != nil) != wantChange {
			t.Fatalf("set dismissed=%v on %d: changed=%v, %v, want changed=%v", dismissed, seq, m != nil, err, wantChange)
		}
	}
	check := func(seq, input int64, awaiting string, dismissed bool) {
		t.Helper()
		end, err := database.CurrentTurnEnd(ctx, id)
		d := end.WaitDetails
		if err != nil || end.SequenceID != seq || end.Awaiting != awaiting || d == nil || d.InputSequenceID != input || d.InputDismissed != dismissed {
			t.Fatalf("current verdict = %+v (%+v), %v; want turn %d, input %d, %q, dismissed=%v", end, d, err, seq, input, awaiting, dismissed)
		}
	}

	blocked := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	judge(blocked, AwaitingUser, &WaitDetails{InputKind: "blocked", InputAction: "Choose a region"})
	dismiss(blocked, true, true)

	// The unjudged error and background report are not answers.
	add(CreateMessageParams{Type: MessageTypeError, MarkAgentDone: true})
	background := add(CreateMessageParams{Type: MessageTypeUser, UserData: map[string]bool{"background_job": true}, MarkAgentStart: true})
	snapshot := previous(background+1, blocked, true)
	dismiss(blocked, false, true)
	progress := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	judge(progress, AwaitingWork, snapshot)
	check(progress, blocked, AwaitingUser, false)

	later := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	snapshot = previous(later, blocked, false)
	dismiss(blocked, true, true)
	judge(later, AwaitingWork, snapshot)
	check(later, blocked, AwaitingWork, true)
	dismiss(blocked, false, true)
	check(later, blocked, AwaitingUser, false)
	// The pending work can finish after Undo without starting a new turn.
	if _, err := database.RecordTurnEnd(ctx, id, TurnEnd{SequenceID: later, Awaiting: AwaitingUser}); err != nil {
		t.Fatal(err)
	}
	check(later, blocked, AwaitingUser, false)

	// A new judgment or a real reply ends the search for a blocker.
	resolved := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	judge(resolved, AwaitingWork, nil)
	dismiss(blocked, true, false)
	next := add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true})
	previous(next, 0, false)
	judge(next, AwaitingUser, &WaitDetails{InputKind: "blocked", InputAction: "Choose a color"})
	add(CreateMessageParams{Type: MessageTypeUser, MarkAgentStart: true})
	dismiss(next, true, false)
	previous(add(CreateMessageParams{Type: MessageTypeAgent, MarkAgentDone: true}), 0, false)
}
