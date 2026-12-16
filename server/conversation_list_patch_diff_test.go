package server

import (
	"encoding/json"
	"testing"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
)

func mkConv(id, slug string, working bool) ConversationWithState {
	s := slug
	now := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	return ConversationWithState{
		ConversationListItem: db.ConversationListItem{
			Conversation: generated.Conversation{
				ConversationID:      id,
				Slug:                &s,
				UserInitiated:       true,
				CreatedAt:           now,
				UpdatedAt:           now,
				ConversationOptions: "{}",
			},
		},
		Working: working,
	}
}

func TestComputeListPatchAdd(t *testing.T) {
	ops, err := computeListPatch(nil, []ConversationWithState{mkConv("a", "alpha", false)})
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Op != "add" || ops[0].Path != "/0" {
		t.Fatalf("unexpected ops: %+v", ops)
	}
	roundTrip(t, nil, []ConversationWithState{mkConv("a", "alpha", false)}, ops)
}

func TestComputeListPatchRemove(t *testing.T) {
	old := []ConversationWithState{mkConv("a", "alpha", false), mkConv("b", "beta", false)}
	ops, err := computeListPatch(old, []ConversationWithState{mkConv("a", "alpha", false)})
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Op != "remove" || ops[0].Path != "/1" {
		t.Fatalf("unexpected ops: %+v", ops)
	}
	roundTrip(t, old, []ConversationWithState{mkConv("a", "alpha", false)}, ops)
}

func TestComputeListPatchReplaceField(t *testing.T) {
	old := []ConversationWithState{mkConv("a", "alpha", false)}
	new := []ConversationWithState{mkConv("a", "alpha", true)}
	ops, err := computeListPatch(old, new)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Op != "replace" || ops[0].Path != "/0/working" {
		t.Fatalf("unexpected ops: %+v", ops)
	}
	roundTrip(t, old, new, ops)
}

func TestComputeListPatchReorder(t *testing.T) {
	old := []ConversationWithState{
		mkConv("a", "alpha", false),
		mkConv("b", "beta", false),
		mkConv("c", "gamma", false),
	}
	new := []ConversationWithState{
		mkConv("b", "beta", false),
		mkConv("a", "alpha", false),
		mkConv("c", "gamma", false),
	}
	ops, err := computeListPatch(old, new)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, old, new, ops)
}

// TestComputeListPatchAddOmitemptyField makes sure that when a field is
// absent from the old item (e.g. an `omitempty` JSON field) and present in
// the new item, the resulting op is `add` rather than `replace`. RFC 6902
// `replace` requires the target to exist; emitting `replace` here would
// cause clients to reject the patch with "missing object key".
func TestComputeListPatchAddOmitemptyField(t *testing.T) {
	old := []ConversationWithState{mkConv("a", "alpha", false)}
	new := []ConversationWithState{mkConv("a", "alpha", false)}
	new[0].GitWorktreeRoot = "/tmp/worktree"
	ops, err := computeListPatch(old, new)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 1 || ops[0].Op != "add" || ops[0].Path != "/0/git_worktree_root" {
		t.Fatalf("expected single add of /0/git_worktree_root, got %+v", ops)
	}
	roundTrip(t, old, new, ops)
}

// What a conversation awaits changes with each turn. Every change is a
// replace of the row's field: shipped apps can't apply a patch that adds a
// field to a row, takes one away, or makes one null, and reset the list
// stream instead.
func TestComputeListPatchAwaiting(t *testing.T) {
	list := func(awaiting string) []ConversationWithState {
		l := []ConversationWithState{mkConv("a", "alpha", false)}
		l[0].Awaiting = awaiting
		return l
	}
	states := []string{"", db.AwaitingUser, db.AwaitingWork, ""}
	for i := range states[1:] {
		old, new := list(states[i]), list(states[i+1])
		ops, err := computeListPatch(old, new)
		if err != nil {
			t.Fatal(err)
		}
		if want := `"` + states[i+1] + `"`; len(ops) != 1 || ops[0].Op != "replace" || ops[0].Path != "/0/awaiting" || string(ops[0].Value) != want {
			t.Fatalf("%q to %q: ops = %+v, want one replace of /0/awaiting by %s", states[i], states[i+1], ops, want)
		}
		roundTrip(t, old, new, ops)
	}
}

func TestComputeListPatchIdentity(t *testing.T) {
	old := []ConversationWithState{mkConv("a", "alpha", false)}
	ops, err := computeListPatch(old, old)
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) != 0 {
		t.Fatalf("expected no ops, got %+v", ops)
	}
}

func TestComputeListPatchAddRemoveReplaceCombo(t *testing.T) {
	old := []ConversationWithState{
		mkConv("a", "alpha", false),
		mkConv("b", "beta", false),
		mkConv("c", "gamma", false),
	}
	new := []ConversationWithState{
		mkConv("d", "delta", false),
		mkConv("c", "gamma-renamed", false),
		mkConv("a", "alpha", true),
	}
	ops, err := computeListPatch(old, new)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, old, new, ops)
}

func roundTrip(t *testing.T, old, new []ConversationWithState, ops []conversationListPatchOp) {
	t.Helper()
	got, err := applyTestPatch(old, ops)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(new)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("apply mismatch:\n got=%s\nwant=%s\n ops=%+v", gotJSON, wantJSON, ops)
	}
}
