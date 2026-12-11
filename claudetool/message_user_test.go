package claudetool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIsEmoji(t *testing.T) {
	for _, s := range []string{"👍", "❤️", "1️⃣", "🇫🇷", "👩🏽‍💻", "✅", "🎉", "‼️", "⁉️", "〽️"} {
		if !isEmoji(s) {
			t.Errorf("isEmoji(%q) = false", s)
		}
	}
	for _, s := range []string{"", "ok", "1", "👍👍", "…", " 👍x", ":+1:", "->", "\uFE0F", "a\uFE0F", ".\uFE0F", "!"} {
		if isEmoji(s) {
			t.Errorf("isEmoji(%q) = true", s)
		}
	}
}

type noMessages struct{}

func (noMessages) FindUserMessageBySequence(context.Context, int64) (UserMessage, bool, error) {
	return UserMessage{}, false, nil
}

func TestMessageUserReactionWithoutReplyToRefused(t *testing.T) {
	for _, in := range []MessageUserInput{
		{Reaction: "👍"},
		{Text: "hi", ReplyTo: -1, EndTurn: true},
	} {
		if out := runMessageUser(context.Background(), noMessages{}, nil, t.TempDir(), in); out.Error == nil {
			t.Errorf("%+v: sent", in)
		}
	}
}

// fakeChat records what it is sent, refusing messages with sendErr and
// reactions with reactErr.
type fakeChat struct {
	sent              []string
	sendErr, reactErr error
	attachments       []MessageUserAttachment
}

func TestMessageUserSendsChatAttachments(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "photo.png"), []byte("image bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	finder := oneMessage{UserMessage{ID: "m1", SequenceID: 17, ExternalID: "ext-1"}}
	for _, text := range []string{"here it is", ""} {
		t.Run(text, func(t *testing.T) {
			chat := &fakeChat{reactErr: errors.New("reaction refused")}
			out := runMessageUser(t.Context(), finder, chat, dir, MessageUserInput{
				Text: text, Attachments: []string{"photo.png", "photo.png"},
				ReplyTo: 17, Reaction: "👍", EndTurn: true,
			})
			if out.Error != nil || !out.EndTurn {
				t.Fatalf("send image: %+v", out)
			}
			if want := []string{"send " + text + " reply-to ext-1"}; !slices.Equal(chat.sent, want) {
				t.Fatalf("sent %q, want %q", chat.sent, want)
			}
			if len(chat.attachments) != 1 || chat.attachments[0].Path != filepath.Join(dir, "photo.png") {
				t.Fatalf("attachments = %+v", chat.attachments)
			}
			if d := out.Display.(MessageUserDisplay); len(d.Attachments) != 1 || d.TargetMessageID != "m1" {
				t.Fatalf("display = %+v", d)
			}
			if !strings.Contains(out.LLMContent[0].Text, "reaction refused") {
				t.Fatalf("reaction failure after sending image was lost: %+v", out)
			}
		})
	}
}

func (c *fakeChat) Send(_ context.Context, text, format string, attachments []MessageUserAttachment, target UserMessage) error {
	if c.sendErr != nil {
		return c.sendErr
	}
	if format != FormatText {
		text = format + ":" + text
	}
	c.sent = append(c.sent, "send "+text+" reply-to "+target.ExternalID)
	c.attachments = append(c.attachments, attachments...)
	return nil
}

func (c *fakeChat) React(_ context.Context, target UserMessage, emoji string) error {
	if c.reactErr != nil {
		return c.reactErr
	}
	c.sent = append(c.sent, "react "+emoji+" "+target.ExternalID)
	return nil
}

func (*fakeChat) Description() string { return "Texted from the phone." }

type oneMessage struct{ UserMessage }

func (f oneMessage) FindUserMessageBySequence(_ context.Context, sequenceID int64) (UserMessage, bool, error) {
	return f.UserMessage, f.SequenceID == sequenceID, nil
}

func TestMessageUserStripsChatCitations(t *testing.T) {
	for _, tt := range []struct {
		name, text, want string
	}{
		{"cited prose", " \ue203It works.\ue204 \ue200cite\ue202turn0search0\ue201 ", "It works."},
		{"plain text", "Résumé 👍", "Résumé 👍"},
		{"citations only", " \ue200cite\ue202turn0search0\ue201 ", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			chat := &fakeChat{}
			out := runMessageUser(t.Context(), noMessages{}, chat, t.TempDir(), MessageUserInput{Text: tt.text, EndTurn: true})
			if tt.want == "" {
				if out.Error == nil || len(chat.sent) != 0 || out.EndTurn {
					t.Fatalf("empty message: %+v, sent %q", out, chat.sent)
				}
				return
			}
			if out.Error != nil || !out.EndTurn {
				t.Fatalf("send: %+v", out)
			}
			if want := []string{"send " + tt.want + " reply-to "}; !slices.Equal(chat.sent, want) {
				t.Fatalf("sent %q, want %q", chat.sent, want)
			}
		})
	}
}

// The chat gets each message's format, text if the agent named none; an
// unknown format reaches no chat.
func TestMessageUserFormat(t *testing.T) {
	chat := &fakeChat{}
	for _, in := range []MessageUserInput{
		{Text: "plain"},
		{Text: "plain", Format: FormatText},
		{Text: "**bold**", Format: FormatMarkdown},
		{Text: "<p>hi</p>", Format: FormatHTML},
	} {
		if out := runMessageUser(t.Context(), noMessages{}, chat, t.TempDir(), in); out.Error != nil {
			t.Fatalf("%+v: %v", in, out.Error)
		}
	}
	want := []string{"send plain reply-to ", "send plain reply-to ", "send markdown:**bold** reply-to ", "send html:<p>hi</p> reply-to "}
	if !slices.Equal(chat.sent, want) {
		t.Fatalf("sent %q, want %q", chat.sent, want)
	}
	out := runMessageUser(t.Context(), noMessages{}, chat, t.TempDir(), MessageUserInput{Text: "hi", Format: "rtf"})
	if out.Error == nil || out.Display != nil || len(chat.sent) != len(want) {
		t.Fatalf("unknown format: %+v, sent %q", out, chat.sent)
	}
}

// The chat gets the message, then the reaction. A refused message is an
// error, so the agent learns it was not delivered; a reaction refused after
// its message went out leaves the call standing, with a note.
func TestMessageUserSendsToChat(t *testing.T) {
	finder := oneMessage{UserMessage{ID: "m1", SequenceID: 17, Text: "hello there", ExternalID: "ext-1"}}
	reply := MessageUserInput{Text: "hi", ReplyTo: 17, Reaction: "👍"}
	chat := &fakeChat{}
	out := runMessageUser(t.Context(), finder, chat, t.TempDir(), reply)
	if out.Error != nil {
		t.Fatal(out.Error)
	}
	if want := []string{"send hi reply-to ext-1", "react 👍 ext-1"}; !slices.Equal(chat.sent, want) {
		t.Fatalf("sent %q, want %q", chat.sent, want)
	}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), MessageUserInput{Text: "by sequence", ReplyTo: 17})
	if out.Error != nil || chat.sent[len(chat.sent)-1] != "send by sequence reply-to ext-1" {
		t.Fatalf("sequence reply: %+v, sent %q", out, chat.sent)
	}
	for _, in := range []MessageUserInput{
		{Text: "bad", ReplyTo: 16},
		{Text: "bad", ReplyTo: -1},
	} {
		if got := runMessageUser(t.Context(), finder, chat, t.TempDir(), in); got.Error == nil {
			t.Fatalf("invalid reply target %+v succeeded", in)
		}
	}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), MessageUserInput{Text: "plain"})
	if out.Error != nil || chat.sent[len(chat.sent)-1] != "send plain reply-to " {
		t.Fatalf("plain message: %+v, sent %q", out, chat.sent)
	}
	uiFinder := oneMessage{UserMessage{ID: "ui-1", SequenceID: 19, Text: "from the UI"}}
	out = runMessageUser(t.Context(), uiFinder, chat, t.TempDir(), MessageUserInput{Text: "UI reply", ReplyTo: 19})
	if out.Error != nil || chat.sent[len(chat.sent)-1] != "send UI reply reply-to " {
		t.Fatalf("UI reply: %+v, sent %q", out, chat.sent)
	}

	chat = &fakeChat{sendErr: errors.New("opted_out")}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), reply)
	if out.Error == nil || !strings.Contains(out.Error.Error(), "opted_out") || len(chat.sent) != 0 {
		t.Fatalf("refused send: %v, sent %q", out.Error, chat.sent)
	}
	if d, _ := out.Display.(MessageUserDisplay); !d.ChatFailed {
		t.Fatalf("refused send is not marked for brief view: %+v", out.Display)
	}

	chat = &fakeChat{reactErr: errors.New("line_paused")}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), reply)
	if out.Error != nil || out.Display == nil || !strings.Contains(out.LLMContent[0].Text, "line_paused") || strings.Contains(out.LLMContent[0].Text, "reacted") {
		t.Fatalf("refused reaction after message: %+v", out)
	}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), MessageUserInput{ReplyTo: 17, Reaction: "👍"})
	if out.Error == nil || !strings.Contains(out.Error.Error(), "line_paused") {
		t.Fatalf("refused reaction: %v", out.Error)
	}

	// So is a mistake the chat finds in the call.
	chat = &fakeChat{sendErr: ChatCallError{Err: errors.New("set reply_to")}}
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), MessageUserInput{Text: "hi"})
	if out.Error == nil || out.Error.Error() != "set reply_to" || out.Display != nil {
		t.Fatalf("mistake found by the chat: %+v", out)
	}

	// Mistakes in the call reach no chat, and are not the chat's failures.
	chat = &fakeChat{}
	file := filepath.Join(t.TempDir(), "missing.png")
	for _, in := range []MessageUserInput{
		{Text: "hi", ReplyTo: 999},
		{Text: "see attached", Attachments: []string{file}},
	} {
		out = runMessageUser(t.Context(), finder, chat, t.TempDir(), in)
		if out.Error == nil || out.Display != nil || len(chat.sent) != 0 {
			t.Fatalf("%+v: %+v, sent %q", in, out, chat.sent)
		}
	}

	// ‼️ is a tapback, though ‼ is punctuation.
	out = runMessageUser(t.Context(), finder, chat, t.TempDir(), MessageUserInput{ReplyTo: 17, Reaction: "‼️"})
	if out.Error != nil || !slices.Equal(chat.sent, []string{"react ‼️ ext-1"}) {
		t.Fatalf("‼️: %v, sent %q", out.Error, chat.sent)
	}
	tool := MessageUserTool(finder, chat, NewMutableWorkingDir(t.TempDir()))
	if !strings.Contains(tool.Description, "Texted from the phone.") || strings.Contains(tool.Description, "Attach files by path.") {
		t.Fatalf("description for a chat: %s", tool.Description)
	}
	if MessageUserTool(finder, nil, NewMutableWorkingDir(t.TempDir())).Description != messageUserDescription {
		t.Fatal("description without a chat changed")
	}
}
