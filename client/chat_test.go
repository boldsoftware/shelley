package client

import "testing"

func TestBuildChatRequestIncludesSenderForEitherConversationDirection(t *testing.T) {
	t.Setenv("SHELLEY_CONVERSATION_ID", "sender-conversation")

	for _, target := range []string{"parent-conversation", "child-conversation"} {
		t.Run(target, func(t *testing.T) {
			got := buildChatRequest(chatRequestWire{Message: "progress", Model: "predictable", Cwd: "/tmp/work"}, target)
			if got.SenderConversationID != "sender-conversation" {
				t.Fatalf("SenderConversationID = %q, want sender-conversation", got.SenderConversationID)
			}
		})
	}
}

func TestBuildChatRequestOmitsSenderForSelfChat(t *testing.T) {
	t.Setenv("SHELLEY_CONVERSATION_ID", "same-conversation")

	got := buildChatRequest(chatRequestWire{Message: "resume"}, "same-conversation")
	if got.SenderConversationID != "" {
		t.Fatalf("self-chat request unexpectedly included SenderConversationID: %#v", got)
	}
}

func TestBuildChatRequestOmitsSenderOutsideShelleyTool(t *testing.T) {
	t.Setenv("SHELLEY_CONVERSATION_ID", "")

	got := buildChatRequest(chatRequestWire{Message: "hello"}, "parent-conversation")
	if got.SenderConversationID != "" {
		t.Fatalf("ordinary client request unexpectedly included SenderConversationID: %#v", got)
	}
}

// A timer or tmux session can carry the ID of whichever conversation started
// it long ago; a sender that names itself must not also be attributed to that
// conversation.
func TestBuildChatRequestNamedSourceReplacesEnvironmentSender(t *testing.T) {
	t.Setenv("SHELLEY_CONVERSATION_ID", "stale-conversation")

	got := buildChatRequest(chatRequestWire{Message: "wake", Source: "slack-watch"}, "target-conversation")
	if got.Source != "slack-watch" {
		t.Fatalf("Source = %q, want slack-watch", got.Source)
	}
	if got.SenderConversationID != "" {
		t.Fatalf("named source still carried SenderConversationID: %#v", got)
	}
}
