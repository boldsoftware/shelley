package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/secretdetect"
)

// subagentCheckIns returns the subagent check-ins delivered to conversationID.
func subagentCheckIns(t *testing.T, database *db.DB, conversationID string) []subagentCheckInUserData {
	t.Helper()
	var out []subagentCheckInUserData
	for _, m := range listMessages(t, database, conversationID) {
		if m.Type != string(db.MessageTypeUser) || m.UserData == nil {
			continue
		}
		var data subagentCheckInUserData
		if err := json.Unmarshal([]byte(*m.UserData), &data); err != nil {
			t.Fatal(err)
		}
		if data.SubagentID != "" {
			out = append(out, data)
		}
	}
	return out
}

// sweepSubagentCheckIns sends the check-ins due at now, waits for f's
// parent to take them, and returns all it has had, which should be want.
func sweepSubagentCheckIns(t *testing.T, f *subagentDoneFixture, now time.Time, want int) []subagentCheckInUserData {
	t.Helper()
	checkInOnSubagents(t, f.server, now)
	var got []subagentCheckInUserData
	waitFor(t, 10*time.Second, func() bool {
		q, err := f.database.GetQueuedMessages(t.Context(), f.parentID)
		if err != nil || len(q) != 0 || f.parentMgr.IsAgentWorking() {
			return false
		}
		got = subagentCheckIns(t, f.database, f.parentID)
		return len(got) >= want
	})
	if len(got) != want {
		t.Fatalf("%d check-ins, want %d: %+v", len(got), want, got)
	}
	return got
}

// checkInOnSubagents sends the check-ins due at now.
func checkInOnSubagents(t *testing.T, s *Server, now time.Time) {
	t.Helper()
	due, err := s.dueSubagentCheckIns(t.Context(), now, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, ci := range due {
		if err := s.checkInOnSubagent(t.Context(), ci); err != nil {
			t.Fatal(err)
		}
	}
}

// silentSubagent sets up f's subagent working, asked by its parent for a
// report at start, its last word a minute before (so messages written
// within the same second are news).
func silentSubagent(t *testing.T, f *subagentDoneFixture) {
	t.Helper()
	ctx := t.Context()
	if err := f.database.SetConversationAgentWorking(ctx, f.subagentID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: f.subagentID,
		Type:           db.MessageTypeUser,
		LLMData:        llm.UserStringMessage("Run the full suite."),
		UserData:       senderMessageUserData{SenderConversationID: f.parentID, SenderRelationship: senderRelationshipParent, Text: "Run the full suite."},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: f.subagentID,
		Type:           db.MessageTypeAgent,
		LLMData: llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Running the full suite now."},
			{Type: llm.ContentTypeToolUse, ID: "t1", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)},
		}},
	}); err != nil {
		t.Fatal(err)
	}
}

// shiftSubagentMessages moves the subagent's messages by modifier, an
// SQLite datetime modifier such as '+150 minutes'; only the latest, if
// latest.
func shiftSubagentMessages(t *testing.T, f *subagentDoneFixture, modifier string, latest bool) {
	t.Helper()
	query := "UPDATE messages SET created_at = datetime(created_at, ?) WHERE conversation_id = ?"
	args := []any{modifier, f.subagentID}
	if latest {
		query += " AND sequence_id = (SELECT MAX(sequence_id) FROM messages WHERE conversation_id = ?)"
		args = append(args, f.subagentID)
	}
	if err := f.database.Pool().Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

// A parent hears about a subagent that owes it a report and has been
// silent mid-turn for an hour, and again at two hours; a new message starts
// the silence over. A parent owed nothing, archived or stopped hears
// nothing, nor does one whose subagent is idle.
func TestSubagentCheckIn(t *testing.T) {
	f := newSubagentDoneFixture(t, "Earlier reply.")
	defer stopActiveConversationLoops(f.server)
	ctx := t.Context()
	start := time.Now()

	// Working, but owing nothing.
	shiftSubagentMessages(t, f, "-1 minute", false)
	if err := f.database.SetConversationAgentWorking(ctx, f.subagentID, true); err != nil {
		t.Fatal(err)
	}
	sweepSubagentCheckIns(t, f, start.Add(61*time.Minute), 0)

	// Asked for a report, it goes silent mid-turn; but a child the user
	// started is not the parent's to wait on.
	silentSubagent(t, f)
	setUserInitiated := func(v bool) {
		if err := f.database.Pool().Exec(ctx, "UPDATE conversations SET user_initiated = ? WHERE conversation_id = ?", v, f.subagentID); err != nil {
			t.Fatal(err)
		}
	}
	setUserInitiated(true)
	sweepSubagentCheckIns(t, f, start.Add(61*time.Minute), 0)
	setUserInitiated(false)
	sweepSubagentCheckIns(t, f, start.Add(59*time.Minute), 0)
	sweepSubagentCheckIns(t, f, start.Add(61*time.Minute), 1)
	got := sweepSubagentCheckIns(t, f, start.Add(62*time.Minute), 1)
	for _, want := range []string{
		"Subagent " + f.subSlug + " is mid-turn and has been silent for 1h1m; it owes you a report.",
		`Its latest message (agent): Running the full suite now.; calls bash {"command":"go test ./..."}`,
		"in conversation " + f.subagentID + ":",
		"if it is still silent in 59m, you will hear again.",
	} {
		if !strings.Contains(got[0].Text, want) {
			t.Errorf("check-in lacks %q:\n%s", want, got[0].Text)
		}
	}
	if got[0].SubagentID != f.subagentID || got[0].Slug != f.subSlug {
		t.Errorf("check-in = %+v", got[0])
	}
	// The model sees it attributed.
	sawTag := false
	for _, req := range f.llmSvc.GetRecentRequests() {
		for _, msg := range req.Messages {
			sawTag = sawTag || msg.Role == llm.MessageRoleUser && strings.Contains(messageText(msg), `<subagent_check_in id="`+f.subagentID+`" slug="`+f.subSlug+`">`)
		}
	}
	if !sawTag {
		t.Error("the model did not see the check-in")
	}

	// Idle, it hears from what it waits on, and its parent hears nothing.
	if err := f.database.SetConversationAgentWorking(ctx, f.subagentID, false); err != nil {
		t.Fatal(err)
	}
	sweepSubagentCheckIns(t, f, start.Add(2*time.Hour+time.Minute), 1)
	if err := f.database.SetConversationAgentWorking(ctx, f.subagentID, true); err != nil {
		t.Fatal(err)
	}
	sweepSubagentCheckIns(t, f, start.Add(2*time.Hour+time.Minute), 2)

	// A message at 2h30m starts the silence over.
	if _, err := f.database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: f.subagentID,
		Type:           db.MessageTypeAgent,
		LLMData:        llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "Still going."}}},
	}); err != nil {
		t.Fatal(err)
	}
	shiftSubagentMessages(t, f, "+150 minutes", true)
	sweepSubagentCheckIns(t, f, start.Add(3*time.Hour+29*time.Minute), 2)
	if got := sweepSubagentCheckIns(t, f, start.Add(3*time.Hour+31*time.Minute), 3); !strings.Contains(got[2].Text, "Still going.") {
		t.Fatalf("check-in %q is not about the new message", got[2].Text)
	}

	// Stopped at 4h30m, then archived at 6h30m.
	f.server.mu.Lock()
	f.server.stoppedParents[f.parentID] = true
	f.server.mu.Unlock()
	sweepSubagentCheckIns(t, f, start.Add(4*time.Hour+31*time.Minute), 3)
	f.server.mu.Lock()
	delete(f.server.stoppedParents, f.parentID)
	f.server.mu.Unlock()
	if _, err := f.database.ArchiveConversation(ctx, f.parentID); err != nil {
		t.Fatal(err)
	}
	sweepSubagentCheckIns(t, f, start.Add(6*time.Hour+31*time.Minute), 3)
}

// A parent's message queued behind a stuck turn is owed a report, and the
// silence counts from it.
func TestSubagentCheckInQueuedDelegation(t *testing.T) {
	f := newSubagentDoneFixture(t, "Done with the first task.")
	defer stopActiveConversationLoops(f.server)
	ctx := t.Context()
	start := time.Now()
	shiftSubagentMessages(t, f, "-1 minute", false)
	if err := f.database.SetConversationAgentWorking(ctx, f.subagentID, true); err != nil {
		t.Fatal(err)
	}
	sweepSubagentCheckIns(t, f, start.Add(61*time.Minute), 0)

	ask := func(id, text string, at time.Time) {
		data, _ := json.Marshal(senderMessageUserData{SenderConversationID: f.parentID, SenderRelationship: senderRelationshipParent, Text: text})
		msg, _ := json.Marshal(llm.UserStringMessage(text))
		if _, err := f.database.AppendQueuedMessage(ctx, f.subagentID, db.QueuedMessage{ID: id, Llm: msg, CreatedAt: at, Model: "predictable", UserData: data}, db.SentDraft{}); err != nil {
			t.Fatal(err)
		}
	}
	ask("q1", "Now the second.", start.Add(2*time.Hour))
	sweepSubagentCheckIns(t, f, start.Add(2*time.Hour+59*time.Minute), 0)
	if got := sweepSubagentCheckIns(t, f, start.Add(3*time.Hour+time.Minute), 1); !strings.Contains(got[0].Text, "silent for 3h2m; it owes you a report. Your message of 1h1m ago is still queued behind its turn.") {
		t.Fatalf("check-ins = %+v, want one an hour after the parent's message", got)
	}

	// A later poke in answer does not start the wait over.
	ask("q2", "How is it going?", start.Add(3*time.Hour+2*time.Minute))
	sweepSubagentCheckIns(t, f, start.Add(3*time.Hour+59*time.Minute), 1)
	sweepSubagentCheckIns(t, f, start.Add(4*time.Hour+time.Minute), 2)
}

// After a restart, Shelley waits for a silence's next offset rather than
// catching up on one missed.
func TestSubagentCheckInRestart(t *testing.T) {
	f := newSubagentDoneFixture(t, "Earlier reply.")
	defer stopActiveConversationLoops(f.server)
	shiftSubagentMessages(t, f, "-1 minute", false)
	silentSubagent(t, f)
	start := time.Now()
	if due, err := f.server.dueSubagentCheckIns(t.Context(), start.Add(90*time.Minute), true); err != nil || len(due) != 0 {
		t.Fatalf("priming: %d due, %v", len(due), err)
	}
	sweepSubagentCheckIns(t, f, start.Add(91*time.Minute), 0)
	sweepSubagentCheckIns(t, f, start.Add(2*time.Hour+time.Minute), 1)
}

// A check-in waiting in a busy parent's queue stands for later ones about
// the same silence, and is dropped once the silence is over: its subagent
// said something, stopped working, was stopped or deleted, or no longer
// owes a report. A check-in about a new silence replaces it.
func TestSubagentCheckInQueued(t *testing.T) {
	speak := func(t *testing.T, f *subagentDoneFixture, modifier string) {
		if _, err := f.database.CreateMessage(t.Context(), db.CreateMessageParams{
			ConversationID: f.subagentID,
			Type:           db.MessageTypeAgent,
			LLMData:        llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "Still going."}}},
		}); err != nil {
			t.Fatal(err)
		}
		shiftSubagentMessages(t, f, modifier, true)
	}
	ask := func(t *testing.T, f *subagentDoneFixture, at time.Time) {
		data, _ := json.Marshal(senderMessageUserData{SenderConversationID: f.parentID, SenderRelationship: senderRelationshipParent, Text: "Now the second."})
		msg, _ := json.Marshal(llm.UserStringMessage("Now the second."))
		if _, err := f.database.AppendQueuedMessage(t.Context(), f.subagentID, db.QueuedMessage{ID: "q1", Llm: msg, CreatedAt: at, Model: "predictable", UserData: data}, db.SentDraft{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *subagentDoneFixture)
		end   func(t *testing.T, f *subagentDoneFixture, start time.Time)
		want  int // check-ins delivered
	}{
		{name: "spoke", end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) { speak(t, f, "+0 minutes") }},
		{name: "idle", end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) {
			if err := f.database.SetConversationAgentWorking(t.Context(), f.subagentID, false); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "stopped", end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) {
			f.server.mu.Lock()
			f.server.stoppedParents[f.subagentID] = true
			f.server.mu.Unlock()
		}},
		{name: "deleted", end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) {
			if err := f.database.DeleteConversation(t.Context(), f.subagentID); err != nil {
				t.Fatal(err)
			}
		}},
		{
			name: "unasked",
			// Owing only the parent's queued message, it spoke since.
			setup: func(t *testing.T, f *subagentDoneFixture) {
				if err := f.database.SetConversationAgentWorking(t.Context(), f.subagentID, true); err != nil {
					t.Fatal(err)
				}
				shiftSubagentMessages(t, f, "-3 minutes", false)
				ask(t, f, time.Now().Add(-2*time.Minute))
				speak(t, f, "-1 minute")
			},
			end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) {
				if _, err := f.database.RemoveQueuedMessages(t.Context(), f.subagentID, "q1"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "canceled",
			// Owing a report anyway, it spoke since the parent's follow-up,
			// which the check-in says is queued.
			setup: func(t *testing.T, f *subagentDoneFixture) {
				silentSubagent(t, f)
				shiftSubagentMessages(t, f, "-1 minute", false)
				ask(t, f, time.Now().Add(-2*time.Minute))
			},
			end: func(t *testing.T, f *subagentDoneFixture, _ time.Time) {
				if _, err := f.database.RemoveQueuedMessages(t.Context(), f.subagentID, "q1"); err != nil {
					t.Fatal(err)
				}
			},
		},
		{name: "replaced", want: 1, end: func(t *testing.T, f *subagentDoneFixture, start time.Time) {
			speak(t, f, "+120 minutes")
			checkInOnSubagents(t, f.server, start.Add(3*time.Hour+time.Minute))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSubagentDoneFixture(t, "Earlier reply.")
			defer stopActiveConversationLoops(f.server)
			ctx := t.Context()
			if tc.setup == nil {
				silentSubagent(t, f)
				shiftSubagentMessages(t, f, "-1 minute", false)
			} else {
				tc.setup(t, f)
			}
			start := time.Now()
			f.parentMgr.mu.Lock()
			f.parentMgr.changingSettings = true // hold the queue
			f.parentMgr.mu.Unlock()
			queued := func() int {
				q, err := f.database.GetQueuedMessages(ctx, f.parentID)
				if err != nil {
					t.Fatal(err)
				}
				return len(q)
			}
			for _, at := range []time.Duration{61 * time.Minute, 2*time.Hour + time.Minute} {
				checkInOnSubagents(t, f.server, start.Add(at))
			}
			if n := queued(); n != 1 {
				t.Fatalf("%d queued, want 1 check-in", n)
			}

			tc.end(t, f, start)
			if n := queued(); n > 1 {
				t.Fatalf("%d queued, want at most 1 check-in", n)
			}
			f.parentMgr.mu.Lock()
			f.parentMgr.changingSettings = false
			f.parentMgr.mu.Unlock()
			f.parentMgr.drainQueueIfIdle()
			waitFor(t, 10*time.Second, func() bool { return queued() == 0 })
			waitForIdle(t, f.server, f.parentID)
			got := subagentCheckIns(t, f.database, f.parentID)
			if len(got) != tc.want {
				t.Fatalf("%d check-ins delivered, want %d", len(got), tc.want)
			}
			if tc.want == 1 && !strings.Contains(got[0].Text, "Still going.") {
				t.Fatalf("delivered check-in %q is not about the new silence", got[0].Text)
			}
		})
	}
}

// A check-in's preview of the subagent's latest message redacts secrets
// before it folds the message's whitespace.
func TestSubagentCheckInRedacts(t *testing.T) {
	f := newSubagentDoneFixture(t, "Earlier reply.")
	defer stopActiveConversationLoops(f.server)
	value := "hunter2-pass\n  phrase-of-mine"
	if _, err := f.server.secrets.store(t.Context(), f.parentID, secretdetect.Finding{Kind: "secret", Name: "pass", Value: value, Manual: true}); err != nil {
		t.Fatal(err)
	}
	silentSubagent(t, f)
	if _, err := f.database.CreateMessage(t.Context(), db.CreateMessageParams{
		ConversationID: f.subagentID,
		Type:           db.MessageTypeAgent,
		LLMData:        llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "Logging in with " + value}}},
	}); err != nil {
		t.Fatal(err)
	}
	shiftSubagentMessages(t, f, "-1 minute", false)
	got := sweepSubagentCheckIns(t, f, time.Now().Add(61*time.Minute), 1)
	if text := got[0].Text; strings.Contains(text, "phrase-of-mine") || !strings.Contains(text, "Logging in with "+secretdetect.Marker("pass")) {
		t.Fatalf("check-in does not redact the secret:\n%s", text)
	}
}
