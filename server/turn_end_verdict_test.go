package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/execfile"
	"shelley.exe.dev/llm"
)

// A turn end is announced when the model's verdict says the conversation
// awaits its user, or when, with no such verdict, work it waited on ends
// without starting another turn. A conversation announced after work it was
// judged to wait on awaits its user from then on, by the record too, which
// is made and streamed whether or not anybody is told or the conversation is
// loaded (none is, here).
func TestTurnEndAnnouncedByVerdict(t *testing.T) {
	t.Parallel()
	yes, no := db.AwaitingUser, db.AwaitingWork
	cases := []struct {
		name    string
		quiet   bool   // its turn ends are not announced
		job     bool   // a background job runs when the turn ends
		early   bool   // and is over before the verdict is in
		verdict string // "" for none
		// The announcements so far: once the verdict is in, and once the
		// job, if any, is over.
		judged, idle int
		// What the conversation awaits in the end, and by how many records.
		awaits  string
		records int
	}{
		{name: "awaits the user", verdict: yes, judged: 1, idle: 1, awaits: yes, records: 1},
		{name: "awaits the user while a job runs", job: true, verdict: yes, judged: 1, idle: 1, awaits: yes, records: 1},
		{name: "waits on a job", job: true, verdict: no, judged: 0, idle: 1, awaits: yes, records: 2},
		{name: "waited on a job, over before the verdict", job: true, early: true, verdict: no, judged: 1, idle: 1, awaits: yes, records: 2},
		{name: "waits on work of its own", verdict: no, judged: 0, idle: 0, awaits: no, records: 1},
		{name: "waits on a job, quietly", quiet: true, job: true, verdict: no, judged: 0, idle: 0, awaits: yes, records: 2},
		{name: "awaits the user, quietly", quiet: true, verdict: yes, judged: 0, idle: 0, awaits: yes, records: 1},
		{name: "no verdict", judged: 1, idle: 1},
		{name: "no verdict while a job runs", job: true, judged: 0, idle: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, database, _ := newTestServer(t)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{DisableNotifications: tc.quiet})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
			var endSeq int64
			for _, typ := range []db.MessageType{db.MessageTypeUser, db.MessageTypeAgent} {
				m, err := database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: typ})
				if err != nil {
					t.Fatal(err)
				}
				endSeq = m.SequenceID
			}
			awaits := func(when, want string) {
				t.Helper()
				got, err := database.Awaiting(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("%s, it awaits %q, want %q", when, got, want)
				}
			}
			if tc.job {
				if err := s.recordBackgroundJob(t.Context(), claudetool.BackgroundJob{ID: "job1", ConversationID: id}); err != nil {
					t.Fatal(err)
				}
			}
			s.mu.Lock()
			s.judgingTurnEnds[id] = endSeq
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
			s.settleTurnEnds(id)
			if n := ch.count(); n != 0 {
				t.Fatalf("announced %d times before the verdict", n)
			}
			// Another turn's verdict is not this one's.
			s.turnEndJudged(id, endSeq-1, yes)
			if n := ch.count(); n != 0 {
				t.Fatalf("announced %d times on another turn's verdict", n)
			}
			endJob := func() {
				if err := database.QueriesTx(t.Context(), func(q *generated.Queries) error {
					return q.MarkBackgroundJobNotified(t.Context(), "job1")
				}); err != nil {
					t.Fatal(err)
				}
				s.settleTurnEnds(id)
			}
			if tc.early {
				endJob()
				if n := ch.count(); n != 0 {
					t.Fatalf("announced %d times before the verdict, the job over", n)
				}
			}
			if tc.verdict != "" {
				if _, err := database.RecordTurnEndReply(t.Context(), id, endSeq, db.TurnEndReply{Awaiting: tc.verdict}); err != nil {
					t.Fatal(err)
				}
			}
			s.turnEndJudged(id, endSeq, tc.verdict)
			if n := ch.count(); n != tc.judged {
				t.Fatalf("announced %d times after the verdict, want %d", n, tc.judged)
			}
			if tc.judged == 0 {
				awaits("unannounced", tc.verdict)
			}
			if tc.job && !tc.early {
				endJob()
			}
			s.settleTurnEnds(id)
			if n := ch.count(); n != tc.idle {
				t.Fatalf("announced %d times once idle, want %d", n, tc.idle)
			}
			awaits("once idle", tc.awaits)
			msgs, err := database.ListMessages(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			records := 0
			for _, m := range msgs {
				if m.TurnEnd != nil {
					records++
				}
			}
			if records != tc.records {
				t.Fatalf("%d turn end records, want %d", records, tc.records)
			}
			// The verdict's record was made here, behind the server's back.
			var streamed []db.TurnEnd
			if tc.records == 2 {
				streamed = []db.TurnEnd{{SequenceID: endSeq, Awaiting: yes}}
			}
			if !slices.Equal(ch.turnEnds, streamed) {
				t.Fatalf("streamed turn end records %+v, want %+v", ch.turnEnds, streamed)
			}
			s.mu.Lock()
			owed := s.owedTurnEnds[id]
			s.mu.Unlock()
			if owed != nil {
				t.Fatalf("still owed: %+v", owed)
			}
		})
	}
}

func TestNamedWaitClearsAfterSubagentStops(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		external  bool
		dismissed bool
	}{
		{name: "active blocker"},
		{name: "dismissed blocker", dismissed: true},
		{name: "external wait", external: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s, database, _ := newTestServer(t)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
			setWorking := func(child *generated.Conversation, working bool) {
				t.Helper()
				if err := database.SetConversationAgentWorking(ctx, child.ConversationID, working); err != nil {
					t.Fatal(err)
				}
			}
			first := delegate(t, database, id)
			last, err := database.CreateSubagentConversation(ctx, "other-helper", id, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.external {
				setWorking(first, true)
				setWorking(last, true)
			}
			msg, err := database.CreateMessage(ctx, db.CreateMessageParams{
				ConversationID: id,
				Type:           db.MessageTypeAgent,
				LLMData:        &llm.Message{EndOfTurn: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			seq := msg.SequenceID
			s.mu.Lock()
			s.judgingTurnEnds[id] = seq
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
			wait := "Check from the subagent"
			if tc.external {
				wait = "An external delivery"
			}
			details := &db.WaitDetails{InputKind: "blocked", InputAction: "Choose a region", WaitingOn: []string{wait}}
			if _, err := database.RecordTurnEndReply(ctx, id, seq, db.TurnEndReply{Awaiting: db.AwaitingUser, WaitDetails: details}); err != nil {
				t.Fatal(err)
			}
			s.turnEndJudged(id, seq, db.AwaitingUser)
			if n := ch.count(); n != 1 {
				t.Fatalf("announced %d times after question, want 1", n)
			}
			if tc.dismissed {
				if marker, err := database.SetInputDismissed(ctx, id, seq, true); err != nil || marker == nil {
					t.Fatalf("dismissing the question: marker=%v, error=%v", marker, err)
				}
			}
			check := func(want []string) {
				t.Helper()
				end, err := database.CurrentTurnEnd(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				d := end.WaitDetails
				if end.SequenceID != seq || end.Awaiting != db.AwaitingUser || d == nil ||
					d.InputKind != "blocked" || d.InputSequenceID != seq || d.InputAction != details.InputAction ||
					d.InputDismissed != tc.dismissed || !slices.Equal(d.WaitingOn, want) {
					t.Fatalf("verdict = %+v, details = %+v; want original blocker with waits %v", end, d, want)
				}
			}
			if tc.external {
				// Unrelated work stopping after the verdict is not evidence
				// that Shelley was managing the external wait.
				setWorking(last, true)
			}
			setWorking(first, false)
			s.settleTurnEnds(first.ConversationID)
			check([]string{wait})
			setWorking(last, false)
			s.settleTurnEnds(last.ConversationID)
			s.settleTurnEnds(last.ConversationID)
			wantMarkers := 1
			if tc.external {
				check([]string{wait})
				wantMarkers = 0
			} else {
				check(nil)
			}
			if n := ch.count(); n != 1 || len(ch.turnEnds) != wantMarkers {
				t.Fatalf("announced %d times (want 1), streamed %d corrections (want %d)", n, len(ch.turnEnds), wantMarkers)
			}
		})
	}
}

// While a turn end is being recorded as awaiting its user after all, nobody
// else announces it: the announcement would find the conversation still
// recorded as waiting on its work.
func TestTurnEndAnnouncedAfterItsRecord(t *testing.T) {
	t.Parallel()
	s, database, _ := newTestServer(t)
	ch := recordTurnEnds(t, s)
	conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	owed := &owedTurnEnd{model: "predictable", endSeq: 2, awaiting: db.AwaitingWork, heldForWork: true, recording: true}
	s.mu.Lock()
	s.owedTurnEnds[id] = owed
	s.mu.Unlock()
	s.settleTurnEnds(id)
	if n := ch.count(); n != 0 {
		t.Fatalf("announced %d times ahead of the record", n)
	}
	s.mu.Lock()
	stillOwed := s.owedTurnEnds[id] == owed
	s.mu.Unlock()
	if !stillOwed {
		t.Fatal("the turn end is no longer owed to the one recording it")
	}
}

// A deleted conversation's turn end is owed no longer: its jobs went with it,
// so nothing would come to settle it.
func TestTurnEndNotOwedOnceDeleted(t *testing.T) {
	t.Parallel()
	s, database, _ := newTestServer(t)
	conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	id := conv.ConversationID
	if err := s.recordBackgroundJob(t.Context(), claudetool.BackgroundJob{ID: "job1", ConversationID: id}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.judgingTurnEnds[id] = 2
	s.mu.Unlock()
	s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
	s.mu.Lock()
	owed := s.owedTurnEnds[id]
	s.mu.Unlock()
	if owed == nil {
		t.Fatal("the turn end is not owed")
	}
	if err := s.deleteConversation(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	owed, judging := s.owedTurnEnds[id], s.judgingTurnEnds[id]
	s.mu.Unlock()
	if owed != nil || judging != 0 {
		t.Fatalf("after deletion, owed %+v, judging %d", owed, judging)
	}
}

// A turn end overtaken while its verdict is out: cleared, it is not
// announced; seen, it is not pushed, unless it then waits on work.
func TestTurnEndOvertakenByVerdict(t *testing.T) {
	t.Parallel()
	const endSeq = 2
	see := func(seq int64) func(*testing.T, *Server, string) {
		return func(t *testing.T, s *Server, id string) { s.seeTurnEnd(id, seq) }
	}
	for _, tc := range []struct {
		name     string
		job      bool // a background job runs until the verdict is in,
		early    bool // or is over before it
		overtake func(t *testing.T, s *Server, id string)
		events   int  // announcements
		pushes   bool // whether they're held, to go out
	}{
		{name: "cleared", overtake: func(t *testing.T, s *Server, id string) {
			if _, err := s.startNewGeneration(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "seen", overtake: see(endSeq), events: 1},
		{name: "seen short of its end", overtake: see(endSeq - 1), events: 1, pushes: true},
		{name: "seen, then waited on a job", job: true, overtake: see(endSeq), events: 1, pushes: true},
		{name: "seen, then waited on a job, over before the verdict", job: true, early: true, overtake: see(endSeq), events: 1, pushes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, database, _ := newTestServer(t)
			defer stopActiveConversationLoops(s)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
			for _, typ := range []db.MessageType{db.MessageTypeUser, db.MessageTypeAgent} {
				if _, err := database.CreateMessage(t.Context(), db.CreateMessageParams{ConversationID: id, Type: typ}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.job {
				if err := s.recordBackgroundJob(t.Context(), claudetool.BackgroundJob{ID: "job1", ConversationID: id}); err != nil {
					t.Fatal(err)
				}
			}
			s.mu.Lock()
			s.judgingTurnEnds[id] = endSeq
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
			tc.overtake(t, s, id)
			endJob := func() {
				if err := database.QueriesTx(t.Context(), func(q *generated.Queries) error {
					return q.MarkBackgroundJobNotified(t.Context(), "job1")
				}); err != nil {
					t.Fatal(err)
				}
				s.settleTurnEnds(id)
			}
			switch {
			case tc.early:
				endJob()
				s.turnEndJudged(id, endSeq, db.AwaitingWork)
			case tc.job:
				s.turnEndJudged(id, endSeq, "")
				endJob()
			default:
				s.turnEndJudged(id, endSeq, db.AwaitingUser)
			}
			if n := ch.count(); n != tc.events {
				t.Fatalf("announced %d times, want %d", n, tc.events)
			}
			s.mu.Lock()
			held := s.heldTurnEnds[id] != nil
			if held {
				s.heldTurnEnds[id].timer.Stop()
			}
			s.mu.Unlock()
			if held != tc.pushes {
				t.Fatalf("pushes held = %v, want %v", held, tc.pushes)
			}
		})
	}
}

// A verdict that takes longer than turnEndVerdictGrace doesn't hold the
// announcement up, but can still settle a wait after the announcement.
func TestTurnEndVerdictGrace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		job     bool
		stopped bool
		verdict string
	}{
		{name: "idle", verdict: db.AwaitingUser},
		{name: "running job", job: true, verdict: db.AwaitingUser},
		{name: "stopped subagent", stopped: true, verdict: db.AwaitingUser},
		{name: "stopped subagent, still awaits work", stopped: true, verdict: db.AwaitingWork},
	} {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()
			s, database, _ := newTestServer(t)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
			if tc.job {
				if err := s.recordBackgroundJob(ctx, claudetool.BackgroundJob{ID: "job1", ConversationID: id}); err != nil {
					t.Fatal(err)
				}
			}
			var child *generated.Conversation
			if tc.stopped {
				child = delegate(t, database, id)
				if err := database.SetConversationAgentWorking(ctx, child.ConversationID, true); err != nil {
					t.Fatal(err)
				}
			}
			msg, err := database.CreateMessage(ctx, db.CreateMessageParams{
				ConversationID: id,
				Type:           db.MessageTypeAgent,
				LLMData:        &llm.Message{EndOfTurn: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			s.mu.Lock()
			s.judgingTurnEnds[id] = msg.SequenceID
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
			if child != nil {
				if err := database.SetConversationAgentWorking(ctx, child.ConversationID, false); err != nil {
					t.Fatal(err)
				}
				s.settleTurnEnds(child.ConversationID)
			}
			time.Sleep(turnEndVerdictGrace - time.Nanosecond)
			synctest.Wait()
			if n := ch.count(); n != 0 {
				t.Fatalf("%s: announced %d times within the grace period", tc.name, n)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			// Idle, it is announced; waiting on the job, it is owed.
			want := 1
			if tc.job {
				want = 0
			}
			if n := ch.count(); n != want {
				t.Fatalf("%s: announced %d times after the grace period, want %d", tc.name, n, want)
			}
			waits := []string{"Follow-up check"}
			details := &db.WaitDetails{WaitingOn: waits}
			if _, err := database.RecordTurnEndReply(ctx, id, msg.SequenceID, db.TurnEndReply{Awaiting: tc.verdict, WaitDetails: details}); err != nil {
				t.Fatal(err)
			}
			checkWaits := func(want []string) {
				t.Helper()
				end, err := database.CurrentTurnEnd(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if end.Awaiting != tc.verdict || end.WaitDetails == nil || !slices.Equal(end.WaitDetails.WaitingOn, want) {
					t.Fatalf("%s: verdict = %+v, details = %+v; want %q with waits %v", tc.name, end, end.WaitDetails, tc.verdict, want)
				}
			}
			s.settleTurnEnds(id)
			checkWaits(waits) // The judgment callback hasn't run yet.
			s.turnEndJudged(id, msg.SequenceID, tc.verdict)
			wantMarkers := 0
			if tc.stopped && tc.verdict == db.AwaitingUser {
				waits = nil
				wantMarkers = 1
			}
			checkWaits(waits)
			s.settleTurnEnds(id)
			checkWaits(waits)
			if n := ch.count(); n != 1 || len(ch.turnEnds) != wantMarkers {
				t.Fatalf("%s: announced %d times after a late verdict (want 1), streamed %d corrections (want %d)", tc.name, n, len(ch.turnEnds), wantMarkers)
			}
		})
	}
}

// The model's verdict decides whether a real turn's end is announced, and the
// end-of-turn hook is told it.
func TestTurnEndVerdictFromModel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := NewTestHarness(t)
		defer stopActiveConversationLoops(h.server)
		if err := h.db.DeleteFeatureFlagOverride(t.Context(), FlagAwaitingUser.Name); err != nil {
			t.Fatal(err)
		}
		h.server.hooksDir = t.TempDir()
		out := filepath.Join(t.TempDir(), "hook.json")
		if err := execfile.WriteFile(filepath.Join(h.server.hooksDir, hookEndOfTurn), []byte("#!/bin/sh\ncat > "+out+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ch := recordTurnEnds(t, h.server)

		h.NewConversation("echo: compiling (still working)", "")
		synctest.Wait()
		if got := awaiting(t, h); got != db.AwaitingWork {
			t.Fatalf("awaiting = %q, want %q", got, db.AwaitingWork)
		}
		if n := ch.count(); n != 0 {
			t.Fatalf("announced %d times a turn end that doesn't await the user", n)
		}

		h.Chat("echo: water the basil")
		synctest.Wait()
		if n := ch.count(); n != 1 {
			t.Fatalf("announced %d times, want 1", n)
		}
		var input EndOfTurnHookInput
		for range 100 {
			if data, err := os.ReadFile(out); err == nil && json.Unmarshal(data, &input) == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if input.Awaiting != db.AwaitingUser || input.FinalResponse != "water the basil" {
			t.Fatalf("hook input = %+v", input)
		}
	})
}

// A conversation that carries on by itself takes back the push for its last
// turn end: the turn that starts may change what the user was told.
func TestTurnStartClearsPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newExeNotifyTestServer(t)
		defer stopActiveConversationLoops(s)
		s.exeNotifyOnce.Do(func() { s.exeNotifyDetected = true })
		var mu sync.Mutex
		var sent []string
		s.hookClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			var body map[string]any
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Errorf("decode hook request: %v", err)
			}
			mu.Lock()
			if body["clear"] == true {
				sent = append(sent, "clear")
			} else {
				sent = append(sent, "push")
			}
			mu.Unlock()
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		})}
		took := func() string {
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			got := strings.Join(sent, " ")
			sent = nil
			return got
		}
		conv, err := s.db.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		id := conv.ConversationID
		postChatMessage(t, s, id, "echo: one")
		synctest.Wait()
		time.Sleep(turnSeenGrace)
		if got := took(); got != "push" {
			t.Fatalf("sent %q, want a push", got)
		}

		// A background job's notice starts a turn.
		cm, err := s.getOrCreateConversationManager(t.Context(), id, "")
		if err != nil {
			t.Fatal(err)
		}
		qm := db.QueuedMessage{ID: "q1", Llm: []byte(`{"Role":0,"Content":[{"Type":2,"Text":"echo: two"}]}`)}
		if _, err := s.db.AppendQueuedMessage(t.Context(), id, qm, db.SentDraft{}); err != nil {
			t.Fatal(err)
		}
		cm.drainQueueIfIdle()
		if got := took(); got != "clear" {
			t.Fatalf("sent %q when a turn started, want a clear", got)
		}
		time.Sleep(turnSeenGrace)
		if got := took(); got != "push" {
			t.Fatalf("sent %q after that turn, want a push", got)
		}
	})
}
