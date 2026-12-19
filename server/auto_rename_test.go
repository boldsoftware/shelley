package server

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"

	"shelley.exe.dev/db"
)

func newAutoRenameHarness(t *testing.T) *TestHarness {
	t.Helper()
	h := NewTestHarness(t)
	h.convOpts = &db.ConversationOptions{DisableNotifications: true}
	if err := h.db.SetFeatureFlagOverride(t.Context(), FlagAutoRename.Name, "true"); err != nil {
		t.Fatal(err)
	}
	return h
}

// renameOffers counts the turn-end requests that offered a rename.
func renameOffers(h *TestHarness) int {
	n := 0
	for _, req := range h.llm.GetRecentRequests() {
		last := req.Messages[len(req.Messages)-1]
		if text := last.Content[0].Text; strings.HasPrefix(text, "<turn_end_request>") && strings.Contains(text, `"rename":`) {
			n++
		}
	}
	return n
}

func slugOf(t *testing.T, h *TestHarness) string {
	t.Helper()
	conv, err := h.db.GetConversationByID(t.Context(), h.convID)
	if err != nil {
		t.Fatal(err)
	}
	return derefString(conv.Slug)
}

func renameNotices(t *testing.T, h *TestHarness) []db.RenameNotice {
	t.Helper()
	var notices []db.RenameNotice
	for _, row := range listMessages(t, h.db, h.convID) {
		if row.Type != string(db.MessageTypeRename) {
			continue
		}
		var n db.RenameNotice
		if err := json.Unmarshal([]byte(*row.UserData), &n); err != nil {
			t.Fatal(err)
		}
		if !row.ExcludedFromContext {
			t.Fatal("rename notice is in context")
		}
		notices = append(notices, n)
	}
	return notices
}

// After the first turn, Shelley renames the conversation as the reply
// shows, whether or not the name from the first message has arrived yet,
// and never again after.
func TestAutoRename(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newAutoRenameHarness(t)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil\nRename: herb-garden | the work is the whole garden", "")
		synctest.Wait()
		if got := slugOf(t, h); got != "herb-garden" || renameOffers(h) != 1 {
			t.Fatalf("after turn 1: slug %q, offers %d; want herb-garden, 1", got, renameOffers(h))
		}
		// The notice tells of the replaced name, if it came first.
		notices := renameNotices(t, h)
		names, err := h.db.ListConversationNames(t.Context(), h.convID)
		if err != nil {
			t.Fatal(err)
		}
		if len(names) == 2 {
			want := db.RenameNotice{From: names[0].Slug, To: "herb-garden"}
			if len(notices) != 1 || notices[0] != want {
				t.Fatalf("notices = %+v, want %+v", notices, want)
			}
		} else if len(names) != 1 || len(notices) != 0 {
			t.Fatalf("names %+v, notices %+v", names, notices)
		}

		h.Chat("echo: weed the beds\nRename: weeding | now it is weeding")
		synctest.Wait()
		if got := slugOf(t, h); got != "herb-garden" || renameOffers(h) != 1 {
			t.Fatalf("after turn 2: slug %q, offers %d; want herb-garden, 1", got, renameOffers(h))
		}
	})
}

func TestAutoRenameNeedsFlag(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := NewTestHarness(t)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: water the basil\nRename: herb-garden | x", "")
		synctest.Wait()
		if renameOffers(h) != 0 || slugOf(t, h) == "herb-garden" {
			t.Fatal("renamed with the flag off")
		}
	})
}
