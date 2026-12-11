package claudetool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"shelley.exe.dev/llm"
)

// MessageUserName is the tool through which the agent talks to the user in a
// chat-style conversation: the UI shows the user only their own messages and
// what the agent sends with this tool.
const MessageUserName = "message_user"

// UserMessage is a message the user typed.
type UserMessage struct {
	ID string
	// SequenceID is the message's sequence_id, or for a compaction's copy
	// its original's.
	SequenceID int64
	Text       string
	// ExternalID is the external chat's id for the message, if it came
	// from one (see UserChat).
	ExternalID string
}

// UserMessageFinder resolves the reply target of a message_user call. It is
// implemented by the server package to avoid import cycles.
type UserMessageFinder interface {
	// FindUserMessageBySequence finds a user message by its sequence_id in
	// this conversation, as shown to the model.
	FindUserMessageBySequence(ctx context.Context, sequenceID int64) (m UserMessage, ok bool, err error)
}

// UserChat is an external chat the conversation is bound to, such as the
// user's phone. What message_user sends goes there too. It is implemented
// by the server package. Errors say whether the chat refused or delivery
// is unknown.
type UserChat interface {
	// Send delivers text, written in format, and local attachments as one
	// message, optionally replying to target's external message.
	Send(ctx context.Context, text, format string, attachments []MessageUserAttachment, target UserMessage) error
	// React delivers a reaction to target, the user's message.
	React(ctx context.Context, target UserMessage, emoji string) error
	// Description tells the agent about the chat, in place of
	// messageUserDescription's attachment line.
	Description() string
}

// ChatCallError is a UserChat's error for a mistake in the call, which the
// agent can fix, not a failure in the chat: message_user reports it as is.
type ChatCallError struct{ Err error }

func (e ChatCallError) Error() string { return e.Err.Error() }
func (e ChatCallError) Unwrap() error { return e.Err }

// Formats of message_user's text. Shelley's clients render each; a chat
// may take only FormatText.
const (
	FormatText     = "text"
	FormatMarkdown = "markdown"
	FormatHTML     = "html"
)

// MessageUserInput is the message_user tool's input.
type MessageUserInput struct {
	Text string `json:"text,omitempty"`
	// Format is how Text is written: FormatText (or empty), FormatMarkdown
	// or FormatHTML.
	Format string `json:"format,omitempty"`
	// ReplyTo is Shelley's sequence_id, not the external chat's message ID.
	ReplyTo     int64    `json:"reply_to,omitempty"`
	Reaction    string   `json:"reaction,omitempty"`
	Attachments []string `json:"attachments,omitempty"`
	EndTurn     bool     `json:"end_turn,omitempty"`
}

// MessageUserDisplay is the Display of a successful message_user call. It is
// persisted with the tool result, which is how the UI learns which message a
// reply or reaction targets and which files it may serve.
type MessageUserDisplay struct {
	// TargetMessageID is the resolved reply target: the user's message_id.
	TargetMessageID string `json:"target_message_id,omitempty"`
	// TargetSequenceID is the target's sequence_id, or for a compaction's copy
	// its original's. Forks copy messages with new ids but their sequence_ids,
	// and copies record their original's, so it finds the target's copies.
	TargetSequenceID int64 `json:"target_sequence_id,omitempty"`
	// TargetExcerpt is the start of the target's text, for quoting it.
	TargetExcerpt string                  `json:"target_excerpt,omitempty"`
	Attachments   []MessageUserAttachment `json:"attachments,omitempty"`
	// ChatFailed marks a failed call that failed in the user's chat, not
	// for a mistake in the call: brief view shows it, since the agent may
	// have nothing else to show.
	ChatFailed bool `json:"chat_failed,omitempty"`
}

// MessageUserAttachment is a file sent with a message. Files are referenced
// where they are, not copied.
type MessageUserAttachment struct {
	Path string `json:"path"` // absolute
	Name string `json:"name"`
	Size int64  `json:"size"`
}

const messageUserDescription = `Send a message to the user. The user sees their own messages and what you send with this tool; your other output is hidden from them.
Set format to how you wrote text: text (plain, the default), markdown (when lists, tables, or links help), or html (for what markdown can't show, such as a chart: one self-contained HTML document, shown in a sandboxed frame; if you set colors, set both background and text). Neither markdown nor html can show local files; attach them.
To reply or react to a user message, set reply_to to its sequence_id shown in the message's wrapper.
To react, set reaction to a single emoji and a reply target; text is then optional.
Attach files by path.
Set end_turn when you are done and waiting for the user; then call this tool alone.`

const messageUserSchema = `{
  "type": "object",
  "properties": {
    "text": {"type": "string", "description": "The message, written in format."},
    "format": {"type": "string", "enum": ["text", "markdown", "html"], "description": "How text is written; text if omitted."},
    "reply_to": {"type": "integer", "description": "Shelley sequence_id of the user message to reply or react to, as shown in its wrapper."},
    "reaction": {"type": "string", "description": "A single emoji to react to the reply target message with."},
    "attachments": {"type": "array", "items": {"type": "string"}, "description": "Paths of files to send."},
    "end_turn": {"type": "boolean", "description": "End your turn after sending."}
  }
}`

// targetExcerptRunes is how much of the target's text the display quotes.
const targetExcerptRunes = 200

// MessageUserTool returns the message_user tool. chat, if not nil, is the
// external chat its messages also go to.
func MessageUserTool(finder UserMessageFinder, chat UserChat, wd *MutableWorkingDir) *llm.Tool {
	description := messageUserDescription
	if chat != nil {
		description = strings.Replace(description, "Attach files by path.", chat.Description(), 1)
	}
	return &llm.Tool{
		Name:        MessageUserName,
		Description: description,
		InputSchema: llm.MustSchema(messageUserSchema),
		// Messages reach the user in the order the agent wrote them.
		EndsTurnWhen: func(input json.RawMessage) bool {
			var in MessageUserInput
			return json.Unmarshal(input, &in) == nil && in.EndTurn
		},
		Run: llm.RunJSON(func(ctx context.Context, in MessageUserInput) llm.ToolOut {
			return runMessageUser(ctx, finder, chat, wd.Get(), in)
		}),
	}
}

func runMessageUser(ctx context.Context, finder UserMessageFinder, chat UserChat, cwd string, in MessageUserInput) llm.ToolOut {
	if chat != nil {
		in.Text = llm.StripInlineCitationMarkers(in.Text)
	}
	in.Text = strings.TrimSpace(in.Text)
	in.Reaction = strings.TrimSpace(in.Reaction)
	if in.Text == "" && in.Reaction == "" && len(in.Attachments) == 0 {
		return llm.ErrorfToolOut("nothing to send: set text, reaction, or attachments")
	}
	switch in.Format {
	case "":
		in.Format = FormatText
	case FormatText, FormatMarkdown, FormatHTML:
	default:
		return llm.ErrorfToolOut("format must be text, markdown, or html, not %q; nothing was sent", in.Format)
	}
	if in.ReplyTo < 0 {
		return llm.ErrorfToolOut("reply_to must be a positive sequence_id; nothing was sent")
	}
	if in.Reaction != "" {
		if in.ReplyTo == 0 {
			return llm.ErrorfToolOut("reaction requires reply_to, the sequence_id of the message to react to")
		}
		if !isEmoji(in.Reaction) {
			return llm.ErrorfToolOut("reaction must be a single emoji, got %q", in.Reaction)
		}
	}

	var display MessageUserDisplay
	for _, p := range in.Attachments {
		a, err := messageUserAttachment(cwd, p)
		if err != nil {
			return llm.ErrorToolOut(err)
		}
		if !slices.ContainsFunc(display.Attachments, func(b MessageUserAttachment) bool { return b.Path == a.Path }) {
			display.Attachments = append(display.Attachments, a)
		}
	}

	var result, quoted string
	var target UserMessage
	if in.ReplyTo != 0 {
		found, ok, err := finder.FindUserMessageBySequence(ctx, in.ReplyTo)
		if err != nil {
			return llm.ErrorfToolOut("find user message: %w", err)
		}
		if !ok {
			return llm.ErrorfToolOut("no user message has sequence_id %d; nothing was sent", in.ReplyTo)
		}
		target = found
		display.TargetMessageID = target.ID
		display.TargetSequenceID = target.SequenceID
		display.TargetExcerpt = excerpt(target.Text, targetExcerptRunes)
		quoted = fmt.Sprintf("%q", excerpt(target.Text, 80))
		switch {
		case in.Text == "" && len(in.Attachments) == 0:
			result = "Reacted " + in.Reaction + " to the user's message " + quoted + "."
		case in.Reaction != "":
			result = "Sent, in response to the user's message " + quoted + ", and reacted " + in.Reaction + " to it."
		default:
			result = "Sent, in response to the user's message " + quoted + "."
		}
	} else {
		result = "Sent."
	}
	if chat != nil {
		// The message first: it matters more, and a chat that refuses
		// reactions refuses messages too, so a reaction rarely fails after
		// its message went out. When one does, the call stands.
		failed := func(format string, err error) llm.ToolOut {
			if errors.As(err, new(ChatCallError)) {
				return llm.ErrorToolOut(err)
			}
			return llm.ToolOut{Error: fmt.Errorf(format, err), Display: MessageUserDisplay{ChatFailed: true}}
		}
		hasMessage := in.Text != "" || len(display.Attachments) != 0
		if hasMessage {
			if err := chat.Send(ctx, in.Text, in.Format, display.Attachments, target); err != nil {
				return failed("sending to the user's chat failed: %w", err)
			}
		}
		if in.Reaction != "" {
			err := chat.React(ctx, target, in.Reaction)
			if err != nil && !hasMessage {
				return failed("reacting in the user's chat failed: %w", err)
			}
			if err != nil {
				result = "Sent, in response to the user's message " + quoted + ". But the reaction " + in.Reaction + " failed in the user's chat: " + err.Error()
			}
		}
	}
	return llm.ToolOut{LLMContent: llm.TextContent(result), Display: display, EndTurn: in.EndTurn}
}

func messageUserAttachment(cwd, p string) (MessageUserAttachment, error) {
	if strings.TrimSpace(p) == "" {
		return MessageUserAttachment{}, fmt.Errorf("empty attachment path; nothing was sent")
	}
	p = resolvePath(cwd, p)
	fi, err := os.Stat(p)
	if err != nil {
		return MessageUserAttachment{}, fmt.Errorf("attachment %s: %w; nothing was sent", p, err)
	}
	if !fi.Mode().IsRegular() {
		return MessageUserAttachment{}, fmt.Errorf("attachment %s is not a regular file; nothing was sent", p)
	}
	return MessageUserAttachment{Path: p, Name: fi.Name(), Size: fi.Size()}, nil
}

// isEmoji reports whether s plausibly is one emoji: a single grapheme
// cluster built on a symbol (👍, 🇫🇷, 👩🏽‍💻) or a keycap (1️⃣).
// punctuationEmoji are the emoji that Unicode classes as punctuation.
const punctuationEmoji = "‼⁉〰〽"

func isEmoji(s string) bool {
	if uniseg.GraphemeClusterCount(s) != 1 {
		return false
	}
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.Is(unicode.So, r) || r == '\u20E3' || strings.ContainsRune(punctuationEmoji, r)
	})
}

// NormalizeSpace collapses runs of whitespace for short reply excerpts.
func NormalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func excerpt(s string, n int) string {
	s = NormalizeSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
