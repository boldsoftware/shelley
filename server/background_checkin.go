package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
)

// checkIn is what a check-in is about: a background job still running, or
// a subagent's wait (see subagent_checkin.go).
type checkIn struct {
	jobID, subagentID string
	since, asked      time.Time
}

func (c checkIn) is(o checkIn) bool {
	return c.jobID == o.jobID && c.subagentID == o.subagentID && c.since.Equal(o.since) && c.asked.Equal(o.asked)
}

// checkInOf returns the check-in that userData marks, if it marks one.
func checkInOf(userData []byte) (checkIn, bool) {
	var data struct {
		JobID      string    `json:"background_job_id"`
		JobCheckIn bool      `json:"background_job_check_in"`
		SubagentID string    `json:"subagent_check_in"`
		Since      time.Time `json:"silent_since"`
		Asked      time.Time `json:"asked"`
	}
	if len(userData) == 0 || json.Unmarshal(userData, &data) != nil {
		return checkIn{}, false
	}
	switch {
	case data.JobCheckIn:
		return checkIn{jobID: data.JobID}, true
	case data.SubagentID != "":
		return checkIn{subagentID: data.SubagentID, since: data.Since, asked: data.Asked}, true
	}
	return checkIn{}, false
}

// checkInAllowed reports whether c may still reach this conversation: the
// subagent, its child, is still silent as it reports (subagentStillSilent),
// or the user has not stopped or archived this conversation or an ancestor
// and the job still runs.
func (cm *ConversationManager) checkInAllowed(ctx context.Context, c checkIn) (bool, error) {
	if c.subagentID != "" {
		return cm.server.subagentStillSilent(ctx, c.subagentID, cm.conversationID, c.since, c.asked)
	}
	if held, err := cm.server.heldLine(ctx, cm.conversationID); err != nil || held {
		return false, err
	}
	var jobs []generated.BackgroundJob
	err := cm.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		jobs, err = q.ListRunningBackgroundJobs(ctx, cm.conversationID)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, job := range jobs {
		if job.JobID == c.jobID {
			return true, nil
		}
	}
	return false, nil
}

// heldLine reports whether conversationID or an ancestor was stopped by the
// user (and not started again), archived, interrupted by a restart, or
// deleted: nothing it did not ask for should wake it, nor its subagents.
func (s *Server) heldLine(ctx context.Context, conversationID string) (bool, error) {
	seen := make(map[string]bool)
	for id := conversationID; !seen[id]; {
		seen[id] = true
		s.mu.Lock()
		stopped := s.stoppedParents[id]
		s.mu.Unlock()
		if stopped {
			return true, nil
		}
		conversation, err := s.db.QueriesRes(ctx, func(q *generated.Queries) (generated.Conversation, error) {
			return q.GetConversation(ctx, id)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if conversation.Archived || conversation.TurnInterrupted {
			return true, nil
		}
		if conversation.ParentConversationID == nil {
			return false, nil
		}
		id = *conversation.ParentConversationID
	}
	return true, nil
}

// queueCheckIn reports whether the check-in marked by userData, if any, may
// be queued: it is allowed, and none about the same work is queued already.
// It discards stale ones, which a busy parent might otherwise pile up. The
// caller holds loopLifecycleMu.
func (cm *ConversationManager) queueCheckIn(ctx context.Context, userData []byte) (bool, error) {
	c, ok := checkInOf(userData)
	if !ok {
		return true, nil
	}
	if allowed, err := cm.checkInAllowed(ctx, c); err != nil || !allowed {
		return false, err
	}
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	if err != nil {
		return false, err
	}
	if queued, err = cm.filterCheckIns(ctx, queued); err != nil {
		return false, err
	}
	for _, qm := range queued {
		if existing, ok := checkInOf(qm.UserData); ok && existing.is(c) {
			return false, nil
		}
	}
	return true, nil
}

// filterCheckIns discards stale check-ins without affecting other notices.
// The caller holds loopLifecycleMu.
func (cm *ConversationManager) filterCheckIns(ctx context.Context, queued []db.QueuedMessage) ([]db.QueuedMessage, error) {
	var kept []db.QueuedMessage
	var discard []string
	for _, qm := range queued {
		if c, ok := checkInOf(qm.UserData); ok {
			allowed, err := cm.checkInAllowed(ctx, c)
			if err != nil {
				return nil, err
			}
			if !allowed {
				discard = append(discard, qm.ID)
				continue
			}
		}
		kept = append(kept, qm)
	}
	if len(discard) != 0 {
		if _, err := cm.db.RemoveQueuedMessages(ctx, cm.conversationID, discard...); err != nil {
			return nil, err
		}
		cm.refreshUserWaiting(ctx)
		go cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	}
	return kept, nil
}
