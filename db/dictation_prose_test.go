package db

import (
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/llm"
)

func TestListRecentDictationProse(t *testing.T) {
	d := setupTestDB(t)
	defer d.Close()
	ctx := t.Context()
	c, err := d.CreateConversation(ctx, stringPtr("prose"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.CreateConversation(ctx, stringPtr("other-prose"), true, nil, nil, ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	add := func(id string, typ MessageType, excluded bool, content ...llm.Content) {
		t.Helper()
		_, err := d.CreateMessage(ctx, CreateMessageParams{ConversationID: id, Type: typ, ExcludedFromContext: excluded, LLMData: llm.Message{Content: content}})
		if err != nil {
			t.Fatal(err)
		}
	}
	text := func(s string) llm.Content { return llm.Content{Type: llm.ContentTypeText, Text: s} }
	add(c.ConversationID, MessageTypeUser, false, text("old"))
	add(c.ConversationID, MessageTypeUser, false, text("first"))
	add(c.ConversationID, MessageTypeAgent, false, text("second"), llm.Content{Type: llm.ContentTypeToolUse, ToolInput: []byte(`{"x":"secret"}`)})
	add(c.ConversationID, MessageTypeUser, false, llm.Content{Type: llm.ContentTypeToolResult, ToolResult: []llm.Content{text("tool secret")}})
	add(c.ConversationID, MessageTypeAgent, false, text("third"), llm.Content{Type: llm.ContentTypeText, MediaType: "image/png", Data: strings.Repeat("A", 100000)})
	add(c.ConversationID, MessageTypeAgent, true, text("hidden"))
	add(other.ConversationID, MessageTypeUser, false, text("other conversation"))
	got, err := d.ListRecentDictationProse(ctx, c.ConversationID, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"third", "second", "first"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	got, err = d.ListRecentDictationProse(ctx, c.ConversationID, time.Now().Add(-time.Hour))
	if err != nil || len(got) != 0 {
		t.Fatalf("before messages: %q, %v", got, err)
	}
}
