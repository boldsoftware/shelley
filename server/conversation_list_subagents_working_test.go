package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
)

// A conversation counts its subagents, at any depth, that are working or
// have a running background job, so clients that list only top-level
// conversations can show it busy; the patch stream keeps the count current.
func TestConversationListSubagentsWorking(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	create := func(slug, parentID string) string {
		t.Helper()
		var conv *generated.Conversation
		var err error
		if parentID == "" {
			conv, err = database.CreateConversation(ctx, &slug, true, nil, nil, db.ConversationOptions{})
		} else {
			conv, err = database.CreateSubagentConversation(ctx, slug, parentID, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		return conv.ConversationID
	}
	parent := create("parent", "")
	other := create("other", "")
	child := create("child", parent)
	grandchild := create("grandchild", child)

	initial, next, release, err := server.conversationListStream.connect(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	var streamed []ConversationWithState
	for _, ev := range initial {
		streamed = mustApplyPatch(t, streamed, ev.Patch)
	}
	// check waits for the stream, then GET /api/conversations, to show
	// want: how many of each conversation's subagents are working, once the
	// conversations in agentWorking, and only those, have agent_working set.
	check := func(want map[string]int64, agentWorking ...string) {
		t.Helper()
		for {
			got := make(map[string]int64, len(streamed))
			var gotWorking []string
			for _, c := range streamed {
				got[c.ConversationID] = c.SubagentsWorking
				if c.AgentWorking {
					gotWorking = append(gotWorking, c.ConversationID)
				}
			}
			if maps.Equal(got, want) && slices.Equal(slices.Sorted(slices.Values(gotWorking)), slices.Sorted(slices.Values(agentWorking))) {
				break
			}
			ev, more := next()
			if !more {
				t.Fatalf("streamed subagents_working = %v and agent_working %v, want %v and %v", got, gotWorking, want, agentWorking)
			}
			streamed = mustApplyPatch(t, streamed, ev.Patch)
		}
		w := httptest.NewRecorder()
		server.handleConversations(w, httptest.NewRequest("GET", "/api/conversations", nil))
		var rows []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode %q: %v", w.Body.String(), err)
		}
		if len(rows) != 2 {
			t.Fatalf("listed %d conversations, want the 2 top-level ones", len(rows))
		}
		for _, row := range rows {
			id := row["conversation_id"].(string)
			if got, want := row["subagents_working"], float64(want[id]); got != want {
				t.Errorf("%s: subagents_working = %v, want %v", row["slug"], got, want)
			}
			if got, want := row["agent_working"], slices.Contains(agentWorking, id); got != want {
				t.Errorf("%s: agent_working = %v, want %v", row["slug"], got, want)
			}
		}
	}
	idle := map[string]int64{parent: 0, other: 0, child: 0, grandchild: 0}
	check(idle)

	// A working conversation's own row doesn't count it.
	if err := database.SetConversationAgentWorking(ctx, parent, true); err != nil {
		t.Fatal(err)
	}
	check(idle, parent)
	if err := database.SetConversationAgentWorking(ctx, parent, false); err != nil {
		t.Fatal(err)
	}

	if err := database.SetConversationAgentWorking(ctx, grandchild, true); err != nil {
		t.Fatal(err)
	}
	busy := map[string]int64{parent: 1, other: 0, child: 1, grandchild: 0}
	check(busy, grandchild)
	if err := database.SetConversationAgentWorking(ctx, child, true); err != nil {
		t.Fatal(err)
	}
	check(map[string]int64{parent: 2, other: 0, child: 1, grandchild: 0}, child, grandchild)
	for _, id := range []string{child, grandchild} {
		if err := database.SetConversationAgentWorking(ctx, id, false); err != nil {
			t.Fatal(err)
		}
	}
	check(idle)

	// A subagent whose turn ended but whose background job runs is busy.
	job := claudetool.BackgroundJob{ID: "job", ConversationID: grandchild, StartedAt: time.Now()}
	if err := server.recordBackgroundJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	check(busy)
	// Working as well, it still counts once.
	if err := database.SetConversationAgentWorking(ctx, grandchild, true); err != nil {
		t.Fatal(err)
	}
	check(busy, grandchild)
	if err := database.SetConversationAgentWorking(ctx, grandchild, false); err != nil {
		t.Fatal(err)
	}
	if err := database.QueriesTx(ctx, func(q *generated.Queries) error {
		_, err := q.MarkBackgroundJobExited(ctx, job.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(idle)
}
