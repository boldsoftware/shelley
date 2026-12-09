package client

import (
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
)

// A subagent started from the CLI reports to its parent, which has had no
// turn: the parent wakes and ends a turn of its own.
func TestSubagentAgainstRealServer(t *testing.T) {
	ctx := t.Context()
	database, cc, httpClient, baseURL := newRealServer(t)
	model := "predictable"
	parent, err := database.CreateConversation(ctx, nil, true, nil, &model, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}

	_, err = startSubagent(cc, httpClient, baseURL, parent.ConversationID, subagentRequestWire{
		Prompt: "hi", Slug: "agenda", Source: "agenda-timer", Model: "no-such-model",
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("unknown model: err = %v, want HTTP 400", err)
	}

	resp, err := startSubagent(cc, httpClient, baseURL, parent.ConversationID, subagentRequestWire{
		Prompt: "message_parent_final: agenda ready", Slug: "agenda", Source: "agenda-timer",
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.GetConversationByID(ctx, resp["conversation_id"])
	if err != nil {
		t.Fatal(err)
	}
	if resp["slug"] != "agenda" || child.ParentConversationID == nil || *child.ParentConversationID != parent.ConversationID {
		t.Fatalf("response %v, child %+v", resp, child)
	}
	httpClient.Timeout = 30 * time.Second // fail rather than hang if the parent never wakes
	if err := streamConversation(cc, httpClient, baseURL, parent.ConversationID, func(sr streamResponseWire) bool {
		for _, msg := range sr.Messages {
			if msg.Type == "agent" && msg.EndOfTurn != nil && *msg.EndOfTurn {
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		child.ConversationID:  `"sender_via":"agenda-timer"`,
		parent.ConversationID: `"sender_relationship":"subagent"`,
	} {
		messages, err := database.ListMessages(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(messages, func(m generated.Message) bool {
			return m.UserData != nil && strings.Contains(*m.UserData, want)
		}) {
			t.Errorf("%s has no message with %s", id, want)
		}
	}
}
