package server

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"shelley.exe.dev/db/generated"
)

const (
	liveContextMessages  = 6   // user requests and assistant replies kept
	liveContextPageRows  = 100 // rows read at a time, newest first, until enough are found
	liveContextItemRunes = 800 // per-item cap; keeps well under Live's input limit
)

// liveHistoryItem is one prior text turn in Live's session.input format.
type liveHistoryItem struct {
	Type    string            `json:"type"`
	Role    string            `json:"role"`
	Content []liveHistoryText `json:"content"`
}

type liveHistoryText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Include the latest public note when joining work in progress. Stop looking
// for it at the current request or turn boundary.
func (s *Server) liveContext(ctx context.Context, conversationID string, includeProgress bool) (items []liveHistoryItem, lastSeq int64, err error) {
	var conversation generated.Conversation
	err = s.db.Queries(ctx, func(q *generated.Queries) error {
		conversation, err = q.GetConversation(ctx, conversationID)
		return err
	})
	if err != nil {
		return nil, 0, fmt.Errorf("load live context: %w", err)
	}
	chatMode := liveChatMode(conversation)
	before := int64(math.MaxInt64)
	for len(items) < liveContextMessages {
		var rows []generated.Message
		err = s.db.Queries(ctx, func(q *generated.Queries) error {
			var err error
			rows, err = q.ListMessagesBefore(ctx, generated.ListMessagesBeforeParams{ConversationID: conversationID, SequenceID: before, Limit: liveContextPageRows})
			return err
		})
		if err != nil {
			return nil, 0, fmt.Errorf("load live context: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		if before == math.MaxInt64 {
			lastSeq = rows[0].SequenceID
		}
		before = rows[len(rows)-1].SequenceID
		for i, row := range rows {
			var chat liveChat
			if chatMode {
				// The calls a result answers are in the next older agent
				// row, on this page or past it.
				chat = func() (*generated.Message, error) {
					if j := slices.IndexFunc(rows[i+1:], func(m generated.Message) bool { return m.Type == "agent" }); j >= 0 {
						return &rows[i+1+j], nil
					}
					return s.db.GetAgentMessageBefore(ctx, conversationID, row.SequenceID)
				}
			}
			if includeProgress && (row.Type == "agent" || row.Type == "error") {
				notes, _, ended := liveProgress(row, chat)
				if ended {
					includeProgress = false
				} else if len(notes) > 0 {
					items = append(items, liveHistoryItem{Type: "message", Role: "assistant", Content: []liveHistoryText{{Type: "output_text", Text: strings.TrimPrefix(notes[len(notes)-1], "Agent note: ")}}})
					includeProgress = false
					if len(items) == liveContextMessages {
						break
					}
					continue
				}
			}
			if row.ExcludedFromContext {
				continue
			}
			heard, err := liveHeard(row, chat)
			if err != nil {
				return nil, 0, err
			}
			if heard.text == "" {
				continue
			}
			role, contentType := "assistant", "output_text"
			if heard.user {
				includeProgress = false
				role, contentType = "user", "input_text"
			}
			items = append(items, liveHistoryItem{Type: "message", Role: role, Content: []liveHistoryText{{Type: contentType, Text: truncateRunes(heard.text, liveContextItemRunes)}}})
			if len(items) == liveContextMessages {
				break
			}
		}
	}
	slices.Reverse(items)
	return items, lastSeq, nil
}

func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

// liveSituation is the bounded current state line for Live's instructions.
func (s *Server) liveSituation(conversation *generated.Conversation) string {
	state := "idle"
	if conversation.AgentWorking {
		state = "working"
	}
	situation := "Backend state: " + state + "."
	if cwd := derefString(conversation.Cwd); cwd != "" {
		situation += " Working directory: " + truncateRunes(cwd, 300) + "."
	}
	model := derefString(conversation.Model)
	if model == "" {
		model = s.effectiveDefaultModel(s.getModelList())
	}
	return situation + " Backend model: " + truncateRunes(model, 100) + "."
}
