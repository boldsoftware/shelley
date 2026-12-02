package predictable

import (
	"testing"

	"shelley.exe.dev/llm"
)

// The next-prompt suggestion follows the reply before it. A question gets
// "Yes" and "No" as quick replies; a last line "Quick replies: a,b" gets
// those, split at commas but otherwise verbatim, so tests can try any list.
func TestNextPromptSuggestion(t *testing.T) {
	for reply, want := range map[string]string{
		"water the basil":     `{"quick_replies":[],"suggestion":"echo: More about water the basil"}`,
		"no suggestion":       `{"quick_replies":[],"suggestion":null}`,
		"Prune the rosemary?": `{"quick_replies":["Yes","No"],"suggestion":"echo: More about Prune the rosemary?"}`,
		"Which?\nQuick replies: Option A, Option B,, Yes": `{"quick_replies":["Option A"," Option B",""," Yes"],"suggestion":"echo: More about Which? Quick replies: Option A, Option B,, Yes"}`,
	} {
		resp, err := NewService().Do(t.Context(), &llm.Request{Messages: []llm.Message{
			llm.UserStringMessage("echo: " + reply),
			{Role: llm.MessageRoleAssistant, Content: llm.TextContent(reply)},
			llm.UserStringMessage(`<turn_end_request>{"suggestion": …}</turn_end_request>`),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got := llm.FirstText(resp); got != want {
			t.Errorf("after %q: got %s, want %s", reply, got, want)
		}
	}
}

// The vocabulary is the pairs on the user's "Vocabulary:" lines, and only the
// fields the prompt asks for are answered.
func TestTurnEndVocabulary(t *testing.T) {
	for prompt, want := range map[string]string{
		`{"vocabulary": …}`:                  `{"vocabulary":[{"heard":"XCD","meant":"exed"},{"heard":"Shelly","meant":"Shelley"}]}`,
		`{"suggestion": …, "vocabulary": …}`: `{"quick_replies":[],"suggestion":"echo: More about asked XCD","vocabulary":[{"heard":"XCD","meant":"exed"},{"heard":"Shelly","meant":"Shelley"}]}`,
	} {
		resp, err := NewService().Do(t.Context(), &llm.Request{Messages: []llm.Message{
			llm.UserStringMessage("<user_message>\necho: ask XCD\nVocabulary: XCD=exed,Shelly=Shelley\n(dictated)\n</user_message>"),
			{Role: llm.MessageRoleAssistant, Content: llm.TextContent("asked XCD")},
			llm.UserStringMessage("<turn_end_request>" + prompt + "</turn_end_request>"),
		}})
		if err != nil {
			t.Fatal(err)
		}
		if got := llm.FirstText(resp); got != want {
			t.Errorf("for %s: got %s, want %s", prompt, got, want)
		}
	}
}
