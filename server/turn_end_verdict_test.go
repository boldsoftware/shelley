package server

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/execfile"
)

// A turn end is announced when the model's verdict says the conversation
// awaits its user, or when, with no such verdict, work it waited on ends
// without starting another turn.
func TestTurnEndAnnouncedByVerdict(t *testing.T) {
	t.Parallel()
	yes, no := db.AwaitingUser, db.AwaitingWork
	const endSeq = 7
	cases := []struct {
		name    string
		job     bool   // a background job runs when the turn ends
		early   bool   // and is over before the verdict is in
		verdict string // "" for none
		// The announcements so far: once the verdict is in, and once the
		// job, if any, is over.
		judged, idle int
	}{
		{name: "awaits the user", verdict: yes, judged: 1, idle: 1},
		{name: "awaits the user while a job runs", job: true, verdict: yes, judged: 1, idle: 1},
		{name: "waits on a job", job: true, verdict: no, judged: 0, idle: 1},
		{name: "waited on a job, over before the verdict", job: true, early: true, verdict: no, judged: 1, idle: 1},
		{name: "waits on work of its own", verdict: no, judged: 0, idle: 0},
		{name: "no verdict", judged: 1, idle: 1},
		{name: "no verdict while a job runs", job: true, judged: 0, idle: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, database, _ := newTestServer(t)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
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
			s.turnEndJudged(id, endSeq, tc.verdict)
			if n := ch.count(); n != tc.judged {
				t.Fatalf("announced %d times after the verdict, want %d", n, tc.judged)
			}
			if tc.job && !tc.early {
				endJob()
			}
			s.settleTurnEnds(id)
			if n := ch.count(); n != tc.idle {
				t.Fatalf("announced %d times once idle, want %d", n, tc.idle)
			}
		})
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
// announcement up, and still counts while the turn end is owed.
func TestTurnEndVerdictGrace(t *testing.T) {
	t.Parallel()
	for _, job := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, database, _ := newTestServer(t)
			ch := recordTurnEnds(t, s)
			conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
			if err != nil {
				t.Fatal(err)
			}
			id := conv.ConversationID
			if job {
				if err := s.recordBackgroundJob(t.Context(), claudetool.BackgroundJob{ID: "job1", ConversationID: id}); err != nil {
					t.Fatal(err)
				}
			}
			s.mu.Lock()
			s.judgingTurnEnds[id] = 7
			s.mu.Unlock()
			s.publishConversationState(ConversationState{ConversationID: id, Model: "predictable"})
			time.Sleep(turnEndVerdictGrace - time.Nanosecond)
			synctest.Wait()
			if n := ch.count(); n != 0 {
				t.Fatalf("job %v: announced %d times within the grace period", job, n)
			}
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			// Idle, it is announced; waiting on the job, it is owed.
			want := 1
			if job {
				want = 0
			}
			if n := ch.count(); n != want {
				t.Fatalf("job %v: announced %d times after the grace period, want %d", job, n, want)
			}
			s.turnEndJudged(id, 7, db.AwaitingUser)
			if n := ch.count(); n != 1 {
				t.Fatalf("job %v: announced %d times after a late verdict, want 1", job, n)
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
