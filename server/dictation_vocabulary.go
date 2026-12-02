package server

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// maxVocabularyTermRunes bounds the length of a learned term.
const maxVocabularyTermRunes = 50

//go:embed dictation_vocabulary_prompt.txt
var dictationVocabularyPrompt string

// dictatedMarker ends the text of a dictated user message.
const dictatedMarker = "(dictated)"

// turnDictation returns the texts of the dictated user messages in the turn
// that ends at sequence id endSeq, as recorded: the model sees them wrapped,
// and history does not show where a turn that a tool ended stops.
func (s *Server) turnDictation(ctx context.Context, conversationID string, endSeq int64) ([]string, error) {
	rows, err := s.db.QueriesRes(ctx, func(q *generated.Queries) ([]*string, error) {
		return q.ListTurnUserMessages(ctx, generated.ListTurnUserMessagesParams{ConversationID: conversationID, EndSequenceID: endSeq})
	})
	if err != nil {
		return nil, err
	}
	var texts []string
	for _, data := range rows {
		var m llm.Message
		if data == nil || json.Unmarshal([]byte(*data), &m) != nil {
			continue
		}
		for _, c := range m.Content {
			if text, ok := strings.CutSuffix(strings.TrimSpace(c.Text), dictatedMarker); ok && c.Type == llm.ContentTypeText {
				texts = append(texts, text)
			}
		}
	}
	return texts, nil
}

// learnDictationVocabulary adds to the vocabulary the terms resp says the
// transcription of dictated got wrong.
func (cm *ConversationManager) learnDictationVocabulary(resp *llm.Response, dictated []string, system []llm.SystemContent, history []llm.Message) {
	terms, err := checkedVocabulary(llm.FirstText(resp), dictated, system, history)
	if err != nil {
		cm.logger.Warn("unusable dictation vocabulary", "error", err)
		return
	}
	if len(terms) == 0 {
		return
	}
	if err := learnVocabulary(cm.server.vocabularyPath, terms); err != nil {
		cm.logger.Warn("Failed to learn dictation vocabulary", "error", err)
		return
	}
	cm.logger.Info("Learned dictation vocabulary", "terms", terms)
}

// checkedVocabulary returns the terms of the vocabulary in answer that it can
// check: the misheard text is in the dictation, and the conversation shows
// the term exactly where neither the transcriber nor the model wrote it.
func checkedVocabulary(answer string, dictated []string, system []llm.SystemContent, history []llm.Message) ([]string, error) {
	var reply struct {
		Vocabulary []struct {
			Heard string `json:"heard"`
			Meant string `json:"meant"`
		} `json:"vocabulary"`
	}
	if err := json.Unmarshal([]byte(unfence(answer)), &reply); err != nil {
		return nil, err
	}
	spoken := strings.Join(dictated, "\n")
	var terms []string
	for _, v := range reply.Vocabulary {
		heard, meant := vocabularyTerm(v.Heard), vocabularyTerm(v.Meant)
		if heard != "" && heard != meant && validVocabularyTerm(meant) && utf8.RuneCountInString(meant) <= maxVocabularyTermRunes &&
			heardIn(spoken, heard, meant) && conversationShows(system, history, meant) {
			terms = append(terms, meant)
		}
	}
	return terms, nil
}

// heardIn reports whether spoken has heard as a word, ignoring case unless
// case is all that heard gets wrong.
func heardIn(spoken, heard, meant string) bool {
	if strings.EqualFold(heard, meant) {
		return containsWord(spoken, heard)
	}
	return containsWord(strings.ToLower(spoken), strings.ToLower(heard))
}

// conversationShows reports whether term appears as a word in the system
// prompt, in what a person typed, or in a tool's output. It can't tell all
// that the model or a transcriber wrote apart from these, only the usual.
func conversationShows(system []llm.SystemContent, history []llm.Message, term string) bool {
	for _, s := range system {
		if containsWord(s.Text, term) {
			return true
		}
	}
	for _, m := range history {
		if m.Role != llm.MessageRoleUser {
			continue
		}
		for _, c := range m.Content {
			if c.Type == llm.ContentTypeText && typedText(c.Text) && containsWord(c.Text, term) {
				return true
			}
			if c.ToolError {
				continue
			}
			for _, r := range c.ToolResult {
				if containsWord(r.Text, term) {
					return true
				}
			}
		}
	}
	return false
}

// typedText reports whether user text is what a person typed, as far as its
// wrapping and markers tell: not a dictation or recording transcript, a
// compaction summary, or a message from an agent or Shelley.
func typedText(text string) bool {
	if strings.Contains(text, dictatedMarker) || strings.HasPrefix(text, compactionNotePrefix) {
		return false
	}
	for _, recording := range []string{"Screen recording: [", "Page recording: ", "Review recording: "} {
		if strings.Contains(text, recording) {
			return false
		}
	}
	rest, wrapped := strings.CutPrefix(text, "<")
	if !wrapped {
		return true
	}
	tag := rest[:max(0, strings.IndexAny(rest, " >"))]
	return tag == "user_message" || tag == "external_message" || strings.HasPrefix(tag, "slack_")
}

// containsWord reports whether s contains term with no letter or digit
// directly before or after it.
func containsWord(s, term string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], term)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(term)
		before, _ := utf8.DecodeLastRuneInString(s[:start])
		after, _ := utf8.DecodeRuneInString(s[end:])
		if !isWordRune(before) && !isWordRune(after) {
			return true
		}
		_, size := utf8.DecodeRuneInString(s[start:])
		i = start + size
	}
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
