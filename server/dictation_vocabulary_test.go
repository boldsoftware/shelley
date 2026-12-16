package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/llm"
)

// newVocabularyHarness turns dictation vocabulary on, and next-prompt
// suggestions too with suggest, learning into a file of its own for a server
// that can transcribe.
func newVocabularyHarness(t *testing.T, suggest bool) *TestHarness {
	t.Helper()
	h := newSuggestionHarness(t, suggest)
	if err := h.db.DeleteFeatureFlagOverride(t.Context(), FlagDictationVocabulary.Name); err != nil {
		t.Fatal(err)
	}
	h.server.vocabularyPath = filepath.Join(t.TempDir(), "vocabulary.txt")
	h.server.transcriber = recordingTranscriberFunc(nil)
	return h
}

func turnEndRequests(h *TestHarness) []*llm.Request {
	var out []*llm.Request
	for _, req := range h.llm.GetRecentRequests() {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == llm.MessageRoleUser && len(last.Content) == 1 && strings.HasPrefix(last.Content[0].Text, "<turn_end_request>") {
			out = append(out, req)
		}
	}
	return out
}

func usageMarkers(t *testing.T, h *TestHarness, purpose string) int {
	t.Helper()
	n := 0
	for _, row := range listMessages(t, h.db, h.convID) {
		if row.OtherUsageData != nil && strings.Contains(*row.OtherUsageData, `"purpose":"`+purpose+`"`) {
			n++
		}
	}
	return n
}

func learnedVocabulary(t *testing.T, h *TestHarness) []string {
	t.Helper()
	terms, err := readVocabulary(h.server.vocabularyPath, true)
	if err != nil {
		t.Fatal(err)
	}
	return terms
}

// Without suggestions, a dictated turn gets a request of its own, for the
// vocabulary alone, and a typed turn gets none.
func TestDictationVocabularyLearnsFromDictatedTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newVocabularyHarness(t, false)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: deploy exed\nVocabulary: deploy=Deploy", "")
		synctest.Wait()
		if n := len(turnEndRequests(h)); n != 0 {
			t.Fatalf("turn-end requests after a typed turn = %d, want 0", n)
		}

		// The typed message shows exed; only the dictation and the echo
		// of it show Maisem.
		h.Chat("echo: ask XCD and Mesum\nVocabulary: XCD=exed,Mesum=Maisem\n\n" + dictatedMarker)
		synctest.Wait()
		reqs := turnEndRequests(h)
		if len(reqs) != 1 {
			t.Fatalf("turn-end requests = %d, want 1", len(reqs))
		}
		prompt := reqs[0].Messages[len(reqs[0].Messages)-1].Content[0].Text
		if prompt != turnEndPrompt(turnEndAsk{vocabulary: true}) {
			t.Fatalf("prompt = %q", prompt)
		}
		if got := learnedVocabulary(t, h); !slices.Equal(got, []string{"exed"}) {
			t.Fatalf("vocabulary = %q, want [exed]", got)
		}
		if usageMarkers(t, h, dictationVocabularyPurpose) != 1 || usageMarkers(t, h, nextPromptSuggestionPurpose) != 0 {
			t.Fatal("want one dictation vocabulary usage marker and no suggestion one")
		}
		if text, _ := suggestionState(t, h); text != "" {
			t.Fatalf("suggestion = %q with suggestions off", text)
		}
	})
}

type unavailableTranscriber struct{ recordingTranscriberFunc }

func (unavailableTranscriber) Available() error { return errNoTranscriptionRoute }

// A server that can't transcribe has no use for a vocabulary.
func TestDictationVocabularyNeedsTranscription(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newVocabularyHarness(t, false)
		h.server.transcriber = unavailableTranscriber{}
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: deploy exed", "")
		synctest.Wait()
		h.Chat("echo: ask XCD\nVocabulary: XCD=exed\n" + dictatedMarker)
		synctest.Wait()
		if n := len(turnEndRequests(h)); n != 0 {
			t.Fatalf("turn-end requests = %d, want 0", n)
		}
	})
}

// With suggestions on, one request asks for both.
func TestDictationVocabularyJoinsSuggestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newVocabularyHarness(t, true)
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: deploy exed", "")
		synctest.Wait()
		h.Chat("echo: ask XCD\nVocabulary: XCD=exed\n\n" + dictatedMarker)
		synctest.Wait()
		reqs := turnEndRequests(h)
		if len(reqs) != 2 || reqs[1].Messages[len(reqs[1].Messages)-1].Content[0].Text != turnEndPrompt(turnEndAsk{suggestion: true, vocabulary: true}) {
			t.Fatalf("want a suggestion request and then one for both, got %d", len(reqs))
		}
		if got := learnedVocabulary(t, h); !slices.Equal(got, []string{"exed"}) {
			t.Fatalf("vocabulary = %q, want [exed]", got)
		}
		if text, _ := suggestionState(t, h); !strings.HasPrefix(text, "echo: More about ask XCD") {
			t.Fatalf("suggestion = %q", text)
		}
		if usageMarkers(t, h, nextPromptSuggestionPurpose) != 2 || usageMarkers(t, h, dictationVocabularyPurpose) != 0 {
			t.Fatal("want two suggestion usage markers and no separate vocabulary one")
		}
	})
}

// The model sees user messages wrapped when message_user is offered, and a
// turn that message_user ended has no end-of-turn message in its history;
// neither hides the turn's dictation or shows an earlier turn's.
func TestDictationVocabularyWithMessageUser(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := newVocabularyHarness(t, false)
		h.convOpts.ToolOverrides = map[string]string{claudetool.MessageUserName: "on"}
		defer stopActiveConversationLoops(h.server)
		h.NewConversation("echo: deploy exed", "")
		synctest.Wait()
		h.Chat("echo: ask XCD\nVocabulary: XCD=exed\n" + dictatedMarker)
		synctest.Wait()
		if got := learnedVocabulary(t, h); !slices.Equal(got, []string{"exed"}) {
			t.Fatalf("vocabulary = %q, want [exed]", got)
		}
		h.Chat(`message_user: {"text":"Asked.","end_turn":true}` + "\n" + dictatedMarker)
		synctest.Wait()
		if n := len(turnEndRequests(h)); n != 2 {
			t.Fatalf("turn-end requests = %d, want 2", n)
		}
		h.Chat("echo: thanks")
		synctest.Wait()
		if n := len(turnEndRequests(h)); n != 2 {
			t.Fatalf("turn-end requests = %d after a typed turn, want still 2", n)
		}
	})
}

func TestCheckedVocabulary(t *testing.T) {
	dictated := []string{"ask XCD and Mesum about exelet, cat, and Shelly in release on ClickHouse and Github"}
	system := []llm.SystemContent{{Text: "Maisem reviews deploys in #release. Logs go to ClickHouse via GitHub."}}
	history := []llm.Message{
		llm.UserStringMessage("<user_message>\n" + dictated[0] + " " + dictatedMarker + "\n</user_message>"),
		{Role: llm.MessageRoleAssistant, Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Asking Shelley and Kat."},
			{Type: llm.ContentTypeToolUse, ToolInput: []byte(`{"command":"grep -r exed Shelley Kat"}`)},
		}},
		llm.UserStringMessage(compactionNoteText("c", 1, 2, "Asked Shelley.")),
		llm.UserStringMessage(`<subagent_message conversation_id="c2" slug="s">Kat says hi</subagent_message>`),
		llm.UserStringMessage("Kat walks through it\n\nScreen recording: [/tmp/shelley-uploads/r.webm]"),
		{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeToolResult, ToolError: true, ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "no such directory: Shelley"}}}}},
		{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeToolResult, ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "cmd/exelet/main.go: exed concatenates"}}}}},
	}
	answer := "```json\n" + `{"vocabulary": [
		{"heard": "xcd", "meant": "exed"},
		{"heard": "Mesum", "meant": "Maisem"},
		{"heard": "exelet", "meant": "exelet"},
		{"heard": "Shelly", "meant": "Shelley"},
		{"heard": "cat", "meant": "Kat"},
		{"heard": "and", "meant": "concat"},
		{"heard": "Brian", "meant": "Bryan"},
		{"heard": "release", "meant": "#release"},
		{"heard": "vector", "meant": "Vec<T>"},
		{"heard": "clickhouse", "meant": "ClickHouse"},
		{"heard": "Github", "meant": "GitHub"},
		{"heard": "XCD", "meant": ""}
	]}` + "\n```"
	got, err := checkedVocabulary(answer, dictated, system, history)
	if err != nil {
		t.Fatal(err)
	}
	// Only the model wrote Shelley and Kat, concat is part of a word,
	// Brian is not in the dictation, exelet and ClickHouse were heard
	// right, a term can't start like a comment, and the transcription API
	// rejects angle brackets.
	if want := []string{"exed", "Maisem", "GitHub"}; !slices.Equal(got, want) {
		t.Fatalf("vocabulary = %q, want %q", got, want)
	}
	if _, err := checkedVocabulary("not JSON", dictated, system, history); err == nil {
		t.Fatal("want an error for an answer that is not JSON")
	}
}

func TestContainsWord(t *testing.T) {
	for _, tc := range []struct {
		s, term string
		want    bool
	}{
		{"exe.dev ships", "exe.dev", true},
		{"use exed.", "exed", true},
		{"exedev", "exed", false},
		{"concat cat", "cat", true},
		{"concatenate", "cat", false},
		{"Café", "Caf", false},
	} {
		if got := containsWord(tc.s, tc.term); got != tc.want {
			t.Errorf("containsWord(%q, %q) = %v", tc.s, tc.term, got)
		}
	}
}

func TestLearnVocabulary(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "vocabulary.txt")
	learned := filepath.Join(dir, "vocabulary.learned.txt")
	if err := learnVocabulary(path, []string{"exed", "exelet"}); err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got, want := read(learned), learnedVocabularyHeader+"exed\nexelet\n"; got != want {
		t.Fatalf("learned = %q, want %q", got, want)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("learning created the user's vocabulary file")
	}

	// The user's own terms are not learned again, and a term learned again
	// moves first; the user's file stays as it is.
	mine := "# mine\nMaisem\nexelet\n"
	if err := os.WriteFile(path, []byte(mine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := learnVocabulary(path, []string{"maisem", "exed", "Shelley"}); err != nil {
		t.Fatal(err)
	}
	if got, want := read(learned), learnedVocabularyHeader+"exed\nShelley\n"; got != want {
		t.Fatalf("learned = %q, want %q", got, want)
	}
	if got := read(path); got != mine {
		t.Fatalf("user's file = %q", got)
	}
	got, err := readVocabulary(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"Maisem", "exelet", "exed", "Shelley"}; !slices.Equal(got, want) {
		t.Fatalf("vocabulary = %q, want %q", got, want)
	}
}

// Only the most recently learned terms are kept, while the user's own stay
// first.
func TestLearnVocabularyLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vocabulary.txt")
	if err := os.WriteFile(path, []byte("Maisem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range maxVocabularyTerms + 1 {
		if err := learnVocabulary(path, []string{fmt.Sprintf("term%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	learned, err := readVocabularyFile(learnedVocabularyPath(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(learned) != maxVocabularyTerms || learned[0] != fmt.Sprintf("term%d", maxVocabularyTerms) || slices.Contains(learned, "term0") {
		t.Fatalf("learned = %q", learned)
	}
	got, err := readVocabulary(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := append([]string{"Maisem"}, learned[:maxVocabularyTerms-1]...); !slices.Equal(got, want) {
		t.Fatalf("vocabulary = %q, want %q", got, want)
	}
}

// The user's terms survive a learned vocabulary that can't be read.
func TestReadVocabularyLearnedError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vocabulary.txt")
	if err := os.WriteFile(path, []byte("Maisem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(learnedVocabularyPath(path), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := readVocabulary(path, true)
	if err == nil {
		t.Fatal("want an error for the learned vocabulary")
	}
	if !slices.Equal(got, []string{"Maisem"}) {
		t.Fatalf("vocabulary = %q, want [Maisem]", got)
	}
}

// With learning off, learned terms are not sent; the user's own are either
// way.
func TestTranscriptionKeywordsLearnedVocabulary(t *testing.T) {
	server, database, _ := newTestServer(t)
	server.vocabularyPath = filepath.Join(t.TempDir(), "vocabulary.txt")
	if err := os.WriteFile(server.vocabularyPath, []byte("Maisem\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := learnVocabulary(server.vocabularyPath, []string{"exed"}); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{false, true} {
		if err := database.SetFeatureFlagOverride(t.Context(), FlagDictationVocabulary.Name, strconv.FormatBool(on)); err != nil {
			t.Fatal(err)
		}
		want := []string{"Maisem"}
		if on {
			want = append(want, "exed")
		}
		if got := server.transcriptionKeywords(t.Context()); !slices.Equal(got, want) {
			t.Fatalf("with learning %v, keywords = %q, want %q", on, got, want)
		}
	}
}
