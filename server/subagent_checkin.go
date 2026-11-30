package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// Subagent check-ins keep a parent from waiting forever on a subagent stuck
// mid-turn, in a tool call or model request where no message reaches it.
// While a subagent that owes its parent a report stays silent mid-turn, the
// parent hears about it on the schedule of background job check-ins
// (nextBackgroundCheck), counted from the subagent's latest message. The
// parent can look into it, or keep waiting.
//
// An idle subagent waiting on work of its own needs no check-in: that work
// checks in with the subagent, which can act on it. One that ends its turn
// with a reply has it reported for it (reportUnreportedReply); one whose
// turn was cut off, by the user or a restart, is not covered. As with job
// check-ins, a restart waits for the next offset rather than replaying
// missed ones.

// subagentCheckInPoll is how often Shelley looks for check-ins due.
const subagentCheckInPoll = time.Minute

// subagentSilence is the next check-in due on a silent subagent: next after
// since.
type subagentSilence struct {
	since time.Time
	next  time.Duration
}

func (s *Server) subagentCheckInRoutine() {
	ctx := context.Background()
	primed := false
	poll := func() []subagentCheckIn {
		due, err := s.dueSubagentCheckIns(ctx, time.Now(), !primed)
		if err != nil {
			s.logger.Error("Failed to look for silent subagents", "error", err)
		}
		primed = primed || err == nil
		return due
	}
	poll()
	ticker := time.NewTicker(subagentCheckInPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			due := poll()
			// A parent can block queueing while its loop tears down;
			// it must not hold up check-ins to others.
			for _, ci := range due {
				go func() {
					if err := s.checkInOnSubagent(ctx, ci); err != nil {
						s.logger.Error("Failed to check in on subagent", "conversationID", ci.conv.ConversationID, "error", err)
					}
				}()
			}
		case <-s.shutdownCh:
			return
		}
	}
}

// subagentCheckIn is a check-in due at now on conv, silent through wait;
// the next is due at next.
type subagentCheckIn struct {
	now, next time.Time
	conv      generated.Conversation
	wait      subagentWait
}

// dueSubagentCheckIns returns the check-ins due at now. Priming, at startup,
// it returns none and schedules each silence's next.
func (s *Server) dueSubagentCheckIns(ctx context.Context, now time.Time, prime bool) ([]subagentCheckIn, error) {
	var working []generated.Conversation
	err := s.db.Queries(ctx, func(q *generated.Queries) (err error) {
		working, err = q.ListWorkingSubagents(ctx)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("list working subagents: %w", err)
	}
	s.mu.Lock()
	previous := s.subagentSilences
	s.mu.Unlock()
	silences := make(map[string]subagentSilence)
	var due []subagentCheckIn
	for _, c := range working {
		if !isDelegatedSubagent(c) {
			continue
		}
		silence, ok := previous[c.ConversationID]
		w, err := s.subagentWait(ctx, c)
		if err != nil {
			s.logger.Error("Failed to read subagent's silence", "conversationID", c.ConversationID, "error", err)
			if ok {
				silences[c.ConversationID] = silence
			}
			continue
		}
		if !ok || !silence.since.Equal(w.since) {
			silence = subagentSilence{since: w.since, next: backgroundNudgeBase}
			if prime {
				silence.next = nextBackgroundCheck(now.Sub(w.since))
			}
		}
		if elapsed := now.Sub(w.since); elapsed >= silence.next {
			silence.next = nextBackgroundCheck(elapsed)
			due = append(due, subagentCheckIn{now: now, next: w.since.Add(silence.next), conv: c, wait: w})
		}
		silences[c.ConversationID] = silence
	}
	s.mu.Lock()
	s.subagentSilences = silences
	s.mu.Unlock()
	return due, nil
}

// subagentWait is a parent's wait on a working subagent.
type subagentWait struct {
	// since is when the wait began: the subagent's latest message, or a
	// later one from its parent still queued behind its turn. Only the
	// earliest queued counts, so a parent answering check-ins with
	// messages starts the wait over at most once.
	since time.Time
	// latest is the subagent's latest message, if any; silentSince is its
	// time, or else the subagent's creation.
	latest      *generated.Message
	silentSince time.Time
	// asked is when the parent queued its earliest message still queued,
	// if any.
	asked time.Time
}

func (s *Server) subagentWait(ctx context.Context, c generated.Conversation) (subagentWait, error) {
	w := subagentWait{silentSince: c.CreatedAt}
	err := s.db.Queries(ctx, func(q *generated.Queries) error {
		m, err := q.GetLatestTurnMessage(ctx, c.ConversationID)
		if err == nil {
			w.latest, w.silentSince = &m, m.CreatedAt
		}
		return err
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("load latest message: %w", err)
	}
	for _, qm := range db.ParseQueuedMessages(c.QueuedMessages) {
		if data, ok, _ := parseSenderMessageUserData(qm.UserData); ok && data.SenderRelationship == senderRelationshipParent {
			w.asked = qm.CreatedAt
			break
		}
	}
	w.since = w.silentSince
	if w.asked.After(w.since) {
		w.since = w.asked
	}
	return w, nil
}

// checkInOnSubagent sends ci to the parent of its subagent, if the subagent
// owes it a report.
func (s *Server) checkInOnSubagent(ctx context.Context, ci subagentCheckIn) error {
	now, c, w := ci.now, ci.conv, ci.wait
	if silent, err := s.subagentStillSilent(ctx, c.ConversationID, *c.ParentConversationID, w.since, w.asked); err != nil || !silent {
		return err
	}
	slug := derefString(c.Slug)
	var b strings.Builder
	fmt.Fprintf(&b, "Subagent %s is mid-turn and has been silent for %s; it owes you a report.", slug, roughDuration(now.Sub(w.silentSince)))
	if !w.asked.IsZero() {
		fmt.Fprintf(&b, " Your message of %s ago is still queued behind its turn.", roughDuration(now.Sub(w.asked)))
	}
	if w.latest != nil {
		preview, err := s.messagePreview(ctx, *w.latest)
		if err != nil {
			return err
		}
		label := "Its latest message (" + w.latest.Type + ")"
		if fromParent(*w.latest) {
			label = "Your latest message to it"
		}
		fmt.Fprintf(&b, "\n%s: %s", label, preview)
	}
	fmt.Fprintf(&b, "\n\nIt may be stuck in a tool call or model request; a message to it waits until that returns. Check what it is doing in conversation %s: a hung command of its can be killed. Otherwise keep waiting: its report will wake you, and if it is still silent in %s, you will hear again.",
		c.ConversationID, roughDuration(ci.next.Sub(now)))

	cm, err := s.getOrCreateConversationManager(ctx, *c.ParentConversationID, "")
	if err != nil {
		return fmt.Errorf("load parent conversation: %w", err)
	}
	data := subagentCheckInUserData{SubagentID: c.ConversationID, Slug: slug, Since: w.since, Asked: w.asked, Text: b.String()}
	return cm.injectCheckIn(contextWithTurnUserData(ctx, data), llm.UserStringMessage(data.Text))
}

// injectCheckIn queues message like InjectMessage, but skips a loop
// tearing down rather than wait for it: were the teardown to hang,
// check-ins would pile up waiting.
func (cm *ConversationManager) injectCheckIn(ctx context.Context, message llm.Message) error {
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.mu.Lock()
	modelID, tearingDown := cm.modelID, cm.loopTearingDown
	cm.mu.Unlock()
	if tearingDown {
		cm.logger.Info("Skipped a check-in: the loop is tearing down")
		return nil
	}
	cm.cancelIdleCompaction()
	return cm.queueMessageLocked(ctx, modelID, message, true)
}

// subagentStillSilent reports whether subagentID, a delegated subagent of
// parentID, still waits as it did (see subagentWait), mid-turn, and owes
// parentID a report; and nobody held its line (see heldLine). A deleted one
// does not.
func (s *Server) subagentStillSilent(ctx context.Context, subagentID, parentID string, since, asked time.Time) (bool, error) {
	sub, err := s.db.QueriesRes(ctx, func(q *generated.Queries) (generated.Conversation, error) {
		return q.GetConversation(ctx, subagentID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sub.AgentWorking || !isDelegatedSubagent(sub) || *sub.ParentConversationID != parentID {
		return false, nil
	}
	if held, err := s.heldLine(ctx, subagentID); err != nil || held {
		return false, err
	}
	w, err := s.subagentWait(ctx, sub)
	if err != nil || !w.since.Equal(since) || !w.asked.Equal(asked) {
		return false, err
	}
	// A parent's message still queued is owed a report.
	if !w.asked.IsZero() {
		return true, nil
	}
	msgs, err := s.db.ListMessages(ctx, subagentID)
	if err != nil {
		return false, fmt.Errorf("list subagent messages: %w", err)
	}
	return owesReport(msgs), nil
}

// messagePreview is the start of m's text, of each tool call it makes,
// and the number of results it gives, redacted.
func (s *Server) messagePreview(ctx context.Context, m generated.Message) (string, error) {
	msg, err := convertToLLMMessage(m)
	if err != nil {
		return "", err
	}
	var parts []string
	if text := messageText(msg); text != "" {
		parts = append(parts, text)
	}
	results := 0
	for _, c := range msg.Content {
		switch c.Type {
		case llm.ContentTypeToolUse:
			parts = append(parts, "calls "+c.ToolName+" "+string(c.ToolInput))
		case llm.ContentTypeToolResult:
			results++
		}
	}
	if results != 0 {
		parts = append(parts, fmt.Sprintf("tool results: %d", results))
	}
	for i, part := range parts {
		// Before folding whitespace, which could split a secret's value.
		redacted, err := s.secrets.Redact(ctx, part)
		if err != nil {
			return "", err
		}
		parts[i] = truncateRunes(strings.Join(strings.Fields(redacted), " "), 300)
	}
	return truncateRunes(strings.Join(parts, "; "), 600), nil
}

// roughDuration is d to the minute, or to the second under a minute.
func roughDuration(d time.Duration) string {
	if d < time.Minute {
		return d.Round(time.Second).String()
	}
	return strings.TrimSuffix(d.Round(time.Minute).String(), "0s")
}
