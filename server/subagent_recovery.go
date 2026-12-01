package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// recoverInterruptedSubagents runs before serving, in the transaction clearing
// the stale working flags. Only children working at shutdown are recovered.
func (s *Server) recoverInterruptedSubagents(ctx context.Context, q *generated.Queries, ids []string) error {
	queuedConvs, err := q.ListChannelConversationsWithQueuedMessages(ctx)
	if err != nil {
		return err
	}
	drainsAtStartup := make(map[string]bool, len(queuedConvs))
	for _, conv := range queuedConvs {
		drainsAtStartup[conv.ConversationID] = true
	}
	interrupted := make(map[string]bool, len(ids))
	for _, id := range ids {
		interrupted[id] = true
	}
	visited := make(map[string]bool)
	willReport := make(map[string]bool)
	logError := func(id string, err error) {
		s.logger.Error("Failed to recover interrupted subagent", "conversationID", id, "error", err)
	}
	var recoverChild func(string) error
	recoverChild = func(id string) error {
		if visited[id] {
			return nil
		}
		visited[id] = true
		child, err := q.GetConversation(ctx, id)
		if err != nil {
			return err
		}
		if child.Archived || !isDelegatedSubagent(child) {
			return nil
		}
		allowed, err := s.subagentWakeAllowed(ctx, q, child)
		if err != nil || !allowed {
			return err
		}
		msgs, err := q.ListMessages(ctx, id)
		if err != nil || !owesReport(msgs) {
			return err
		}
		jobs, err := q.CountUnfinishedBackgroundJobs(ctx, id)
		if err != nil {
			return err
		}
		// Visit descendants first: a restart notice from one can itself
		// wake this child, just like a job exit or another queued message.
		children, err := q.GetSubagents(ctx, &id)
		if err != nil {
			return err
		}
		for _, descendant := range children {
			if err := recoverChild(descendant.ConversationID); err != nil {
				logError(descendant.ConversationID, err)
			}
		}
		raw, err := q.GetConversationQueuedMessages(ctx, id)
		if err != nil {
			return err
		}
		queue, err := db.ParseQueuedMessagesStrict(raw)
		if err != nil {
			return err
		}
		blocked := len(queue) > 0 && queue[0].Kind == db.QueuedMessageKindTranscription && queue[0].State != db.QueuedMessageStateReady
		willReport[id] = jobs > 0 || (len(queue) > 0 && drainsAtStartup[id] && !blocked) ||
			(blocked && queue[0].State == db.QueuedMessageStateWorking)
		for _, descendant := range children {
			willReport[id] = willReport[id] || willReport[descendant.ConversationID]
		}
		if willReport[id] || !interrupted[id] || db.LatestTurnEndedWithAgent(msgs, child.CurrentGeneration) {
			return nil
		}
		if !blocked && canResumeSubagent(msgs, child.CurrentGeneration) {
			err := queueSubagentNotice(ctx, q, child, interruptedSubagentUserData{
				ChildID: id, Resume: true, Text: resumeSubagentText,
			})
			willReport[id] = err == nil
			return err
		}
		parentID := *child.ParentConversationID
		if err := s.noticeInterruptedSubagent(ctx, q, child); err != nil {
			return err
		}
		drainsAtStartup[parentID] = true
		return nil
	}
	for _, id := range ids {
		if err := recoverChild(id); err != nil {
			logError(id, err)
		}
	}
	return ctx.Err()
}

const resumeSubagentText = "Shelley restarted during your turn. Continue the parent's task from the saved conversation and tool results. Do not repeat actions already taken. Report back to your parent when done."

// A recovery message starts a normal turn. Do not ask the model to continue
// past an uncertain tool outcome, or keep waking it after repeated restarts.
func canResumeSubagent(msgs []generated.Message, generation int64) bool {
	if alreadyWoken(msgs, true) {
		return false
	}
	pending := make(map[string]bool)
	uncertain := false
	for _, row := range msgs {
		if row.Generation != generation || row.ExcludedFromContext {
			continue
		}

		if row.Type != string(db.MessageTypeAgent) && row.Type != string(db.MessageTypeUser) {
			continue
		}
		msg, err := convertToLLMMessage(row)
		if err != nil {
			return false
		}
		if row.Type == string(db.MessageTypeAgent) {
			// This reply consumed earlier results, including any tool errors.
			uncertain = false
		}
		for _, c := range msg.Content {
			switch c.Type {
			case llm.ContentTypeToolUse:
				pending[c.ID] = true
			case llm.ContentTypeToolResult:
				delete(pending, c.ToolUseID)
				uncertain = uncertain || c.ToolError
			}
		}
	}
	return !uncertain && len(pending) == 0
}

// Search past compaction boundaries: a nudge and a restart each get one try
// until the parent sends another instruction.
func alreadyWoken(msgs []generated.Message, resume bool) bool {
	for i := len(msgs) - 1; i >= 0; i-- {
		row := msgs[i]
		if row.Type != string(db.MessageTypeUser) || row.UserData == nil {
			continue
		}
		if fromParent(row) {
			return false
		}
		var data interruptedSubagentUserData
		if json.Unmarshal([]byte(*row.UserData), &data) == nil && ((resume && data.Resume) || (!resume && data.Nudge)) {
			return true
		}
	}
	return false
}

func (s *Server) subagentWakeAllowed(ctx context.Context, q *generated.Queries, conv generated.Conversation) (bool, error) {
	seen := make(map[string]bool)
	for {
		id := conv.ConversationID
		s.mu.Lock()
		stopped := s.stoppedParents[id]
		s.mu.Unlock()
		if stopped || conv.Archived || seen[id] {
			return false, nil
		}
		if conv.ParentConversationID == nil {
			return true, nil
		}
		seen[id] = true
		var err error
		conv, err = q.GetConversation(ctx, *conv.ParentConversationID)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}

func (s *Server) noticeInterruptedSubagent(ctx context.Context, q *generated.Queries, child generated.Conversation) error {
	parent, err := q.GetConversation(ctx, *child.ParentConversationID)
	if err != nil {
		return err
	}
	name := child.ConversationID
	if slug := derefString(child.Slug); slug != "" {
		name = slug + " (" + name + ")"
	}
	text := fmt.Sprintf("Shelley restarted before subagent %s sent a final report. Shelley could not safely continue its turn automatically.", name)
	return queueSubagentNotice(ctx, q, parent, interruptedSubagentUserData{ChildID: child.ConversationID, Text: text})
}

func queueSubagentNotice(ctx context.Context, q *generated.Queries, target generated.Conversation, data interruptedSubagentUserData) error {
	body, err := json.Marshal(llm.UserStringMessage(data.Text))
	if err != nil {
		return err
	}
	source, err := json.Marshal(data)
	if err != nil {
		return err
	}
	queue, err := db.ParseQueuedMessagesStrict(target.QueuedMessages)
	if err != nil {
		return err
	}
	queue = append(queue, db.QueuedMessage{
		ID: uuid.NewString(), CreatedAt: time.Now().UTC(), Model: derefString(target.Model),
		Llm: body, UserData: source, Inject: !data.Resume && !data.Nudge,
	})
	raw, err := db.MarshalQueuedMessages(queue)
	if err != nil {
		return err
	}
	return q.UpdateConversationQueuedMessages(ctx, generated.UpdateConversationQueuedMessagesParams{
		ConversationID: target.ConversationID, QueuedMessages: raw,
	})
}
