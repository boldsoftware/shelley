package db

import (
	"errors"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/db/generated"
)

// A conversation's id names its files and its VM, so an import refuses
// one that isn't a single path element of printable UTF-8, at any depth,
// and imports nothing.
func TestImportConversationsRefusesUnusableIDs(t *testing.T) {
	t.Parallel()
	database := setupTestDB(t)
	AddTestProject(t, database, "Commands")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	conv := func(id string, parent *string) generated.Conversation {
		return generated.Conversation{
			ConversationID: id, ParentConversationID: parent, UserInitiated: parent == nil,
			CreatedAt: at, UpdatedAt: at, ConversationOptions: "{}", CurrentGeneration: 1, Tags: "[]",
		}
	}
	for _, tc := range []struct{ name, parent, child string }{
		{"newline", "cabc\nMatch all", "chelper"},
		{"tab in subagent", "cparent", "c\thelper"},
		{"DEL in subagent", "cparent", "chelper\x7f"},
		{"invalid UTF-8 in subagent", "cparent", "c\xffhelper"},
		{"slash", "../../escape", "chelper"},
		{"dot-dot subagent", "cparent", ".."},
		{"empty subagent", "cparent", ""},
	} {
		imp := ImportedConversation{
			Conversation: conv(tc.parent, nil),
			Subagents:    []ImportedConversation{{Conversation: conv(tc.child, &tc.parent)}},
		}
		err := database.ImportConversations(t.Context(), "Commands", []ImportConversation{{Conversation: imp}})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "not a single path element of printable UTF-8") {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if _, err := database.GetConversationByID(t.Context(), tc.parent); err == nil {
			t.Fatalf("%s: imported anyway", tc.name)
		}
	}
	// An id Shelley wouldn't make, but could use, imports.
	parent := "My Task 1"
	imp := ImportedConversation{
		Conversation: conv(parent, nil),
		Subagents:    []ImportedConversation{{Conversation: conv("My Task 1 helper", &parent)}},
	}
	if err := database.ImportConversations(t.Context(), "Commands", []ImportConversation{{Conversation: imp}}); err != nil {
		t.Fatal(err)
	}
}
