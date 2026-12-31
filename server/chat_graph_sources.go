package server

import (
	"strings"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/secretdetect"
)

type graphSource struct {
	userSeq          int64
	ID, Text         string
	AnswerID, Answer string
}

// Collect excerpts while reading Git actions. A skipped request still ends
// the previous turn, so its answer can't be attributed to that turn.
type graphSources struct {
	turns          []graphSource
	users, answers int
	skip           bool
}

func (s *graphSources) add(row generated.Message, msg llm.Message) {
	if row.ExcludedFromContext || row.ForkedFromMessageID != nil {
		return
	}
	switch row.Type {
	case "user":
		raw := derefString(row.UserData)
		if !typedUserForLLM(msg, []byte(raw)) || strings.Contains(raw, `"compaction_carried"`) {
			return
		}
		s.users++
		text, _, _ := strings.Cut(userMessageText(msg), "<view_context ")
		text = strings.TrimSpace(text)
		s.skip = text == "" || strings.HasPrefix(text, "/") || strings.Contains(text, "```") || graphPrivateText(text)
		if !s.skip {
			s.turns = append(s.turns, graphSource{userSeq: row.SequenceID, ID: row.MessageID, Text: truncateRunes(text, 600)})
		}
	case "agent":
		for _, c := range msg.Content {
			if c.Type != llm.ContentTypeText || c.Text == "" {
				continue
			}
			s.answers++
			if s.skip || len(s.turns) == 0 {
				continue
			}
			text := strings.TrimSpace(c.Text)
			if text == "" || graphPrivateText(text) {
				continue
			}
			t := &s.turns[len(s.turns)-1]
			if t.Answer != "" {
				s.turns = append(s.turns, graphSource{})
				t = &s.turns[len(s.turns)-1]
			}
			t.AnswerID, t.Answer = row.MessageID, truncateRunes(text, 1800)
		}
	}
}

// Investigations include intermediate reports. For commits use the final answer.
func (s graphSources) selectTurns(investigation bool) []graphSource {
	count := s.users
	if investigation {
		count = max(count, s.answers)
	}
	// Keep previously cited excerpts stable as turns arrive.
	limit := 1800
	for limit > 240 && count*limit > 120_000 {
		limit = max(240, limit*3/4)
	}
	turns := s.turns[:0]
	for _, t := range s.turns {
		t.Answer = truncateRunes(t.Answer, limit)
		if !investigation && t.ID == "" {
			prev := &turns[len(turns)-1]
			prev.AnswerID, prev.Answer = t.AnswerID, t.Answer
		} else {
			turns = append(turns, t)
		}
	}
	return turns[max(0, len(turns)-400):]
}

func graphPrivateText(text string) bool {
	return len(secretdetect.Detect(text)) > 0
}
