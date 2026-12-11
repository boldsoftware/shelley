package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
)

// errChannelEventNoID refuses a texted message without an id: replies to
// it could not be routed back.
var errChannelEventNoID = errors.New("channel event has no id")

// chats returns where message_user's messages also go, and what backs the
// Slack tools, in a conversation with opts. A top-level conversation with
// the Assistant profile answers the texts and Slack events it took, whether
// it is the Assistant or was.
func (cm *ConversationManager) chats(opts db.ConversationOptions) (claudetool.UserChat, claudetool.Slack) {
	if cm.role != roleTopLevel || opts.Profile != db.AssistantProfile || cm.server == nil {
		return nil, nil
	}
	return assistantChat{s: cm.server, conversationID: cm.conversationID}, slackChat{s: cm.server, conversationID: cm.conversationID}
}

// assistantChat is the Assistant's claudetool.UserChat. It is bound to no
// chat: a message or reaction goes to a chat only when it answers a texted
// message, to the chat that message came from. Answers to a web chat's
// messages stay in the conversation, which the chat's page reads. Everything else (an
// answer to a message typed in the UI, to a conversation's or subagent's report, or
// to a scheduled wakeup) stays in the UI. The Slack tools answer Slack events.
type assistantChat struct {
	s              *Server
	conversationID string
}

// route returns the route of the texted message that a message replying to
// target answers, or nil if it answers none. With no target, it answers the
// latest user message, typed or not, and refuses if that is a Slack event:
// the agent may mean to wrap up in Slack, or to answer a text after it.
func (c assistantChat) route(ctx context.Context, target claudetool.UserMessage) (*db.ChannelRoute, error) {
	id := target.ExternalID
	if target.SequenceID == 0 {
		var err error
		if id, err = c.s.db.LatestUserExternalMessageID(ctx, c.conversationID); err != nil {
			return nil, fmt.Errorf("nothing was sent: %w", err)
		}
		if strings.HasPrefix(id, slackChatPrefix) {
			return nil, claudetool.ChatCallError{Err: fmt.Errorf("the latest message is a Slack event: answer it in Slack with %s, without message_user; to answer another message, set reply_to to its sequence_id; nothing was sent", claudetool.SendToThreadName)}
		}
	}
	if id == "" {
		return nil, nil
	}
	route, err := c.s.db.GetChannelRoute(ctx, c.conversationID, id)
	if err != nil {
		return nil, fmt.Errorf("nothing was sent: %w", err)
	}
	return route, nil
}

func (c assistantChat) Send(ctx context.Context, text, format string, attachments []claudetool.MessageUserAttachment, target claudetool.UserMessage) error {
	route, err := c.route(ctx, target)
	if err != nil {
		return err
	}
	if route == nil || route.Endpoint == "" {
		return nil
	}
	// A phone would show markdown's or HTML's markup.
	if format != claudetool.FormatText {
		return claudetool.ChatCallError{Err: errors.New("this message answers a texted message, so it is texted to the user's phone, which shows only plain text: send it with format text, and any table or chart as an attached image; nothing was sent")}
	}
	return c.s.sendChannelChat(ctx, route.Endpoint, text, attachments, target)
}

func (c assistantChat) React(ctx context.Context, target claudetool.UserMessage, emoji string) error {
	if target.ExternalID == "" {
		return nil
	}
	route, err := c.route(ctx, target)
	if err != nil {
		return err
	}
	if route == nil || route.Endpoint == "" {
		return nil
	}
	return c.s.reactChannelChat(ctx, route.Endpoint, target, emoji)
}

// Description implements claudetool.UserChat.
func (assistantChat) Description() string {
	return assistantChatDescription
}

const assistantChatDescription = `Messages wrapped in external_message were texted from the user's phone (iMessage, RCS, or SMS). What answers one is texted back to its chat automatically: a message or reaction whose reply_to is its sequence_id, or one without reply_to while it is the latest message. A phone shows only plain text, so a texted message must have format text and no markdown syntax; send a table or chart as an attached image. Everything else stays in Shelley's apps. Keep texted replies short and few: after 5 without a reply, the chat takes no more until the user writes. Attach local images or files by path; texted, they are uploaded and sent with your text as one message.`
