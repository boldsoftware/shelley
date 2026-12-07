package client

import (
	"testing"

	"shelley.exe.dev/db"
)

func TestArchiveRoundTripAgainstRealServer(t *testing.T) {
	ctx := t.Context()
	database, cc, _, _ := newRealServer(t)

	conv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	id := conv.ConversationID

	for _, archived := range []bool{true, false} {
		action := "unarchive"
		if archived {
			action = "archive"
		}
		Run([]string{"-url", cc.serverURL, action, id})
		got, err := database.GetConversationByID(ctx, id)
		if err != nil {
			t.Fatalf("GetConversationByID: %v", err)
		}
		if got.Archived != archived {
			t.Fatalf("Archived = %v, want %v", got.Archived, archived)
		}
	}
}
