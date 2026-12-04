package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// turnSeenGrace is how long a turn end's pushes wait for a client to see it.
const turnSeenGrace = 5 * time.Second

// heldTurnEnd is a turn end whose pushes wait for a client to see it.
type heldTurnEnd struct {
	seq   int64 // the conversation's latest sequence_id at the turn end
	timer *time.Timer
}

// holdTurnEnd runs push after turnSeenGrace, unless seeTurnEnd sees the turn
// end (through seq) first, or a later turn end of the conversation replaces
// it.
func (s *Server) holdTurnEnd(conversationID string, seq int64, push func()) {
	held := &heldTurnEnd{seq: seq}
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev := s.heldTurnEnds[conversationID]; prev != nil {
		prev.timer.Stop()
	}
	s.heldTurnEnds[conversationID] = held
	held.timer = time.AfterFunc(turnSeenGrace, func() {
		s.mu.Lock()
		due := s.heldTurnEnds[conversationID] == held
		if due {
			delete(s.heldTurnEnds, conversationID)
		}
		s.mu.Unlock()
		if due {
			push()
		}
	})
}

// seeTurnEnd records that the user saw conversationID through sequence_id
// seq: a turn end held up to there is not pushed, and the conversation's
// delivered exe.dev pushes ("turn done", ...) up to there are cleared, if any
// went out since the last clear. Gateways that predate clears reject the
// request, which is logged and otherwise harmless.
func (s *Server) seeTurnEnd(conversationID string, seq int64) {
	s.mu.Lock()
	if held := s.heldTurnEnds[conversationID]; held != nil && held.seq <= seq {
		held.timer.Stop()
		delete(s.heldTurnEnds, conversationID)
	}
	pushed, ok := s.exePushed[conversationID]
	clear := ok && pushed <= seq
	if clear {
		delete(s.exePushed, conversationID)
	}
	s.mu.Unlock()
	if !clear {
		return
	}
	go func() {
		body, err := json.Marshal(map[string]any{"clear": true, "thread_id": exePushThreadID(conversationID)})
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, exeNotifyGatewayURL, bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(shelleyConversationIDHeader, conversationID)
		resp, err := s.hookHTTPClient().Do(req)
		if err != nil {
			s.logger.Warn("failed to clear exe.dev pushes", "conversationID", conversationID, "error", err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			s.logger.Info("exe.dev push clear rejected", "conversationID", conversationID, "status", resp.Status)
		}
	}()
}

// handleConversationSeen is a client, attended and showing the conversation,
// telling it has rendered it through sequence_id. See "Turn seen" in API.md.
func (s *Server) handleConversationSeen(w http.ResponseWriter, r *http.Request, conversationID string) {
	var request struct {
		SequenceID int64 `json:"sequence_id"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.SequenceID <= 0 {
		http.Error(w, "sequence_id is required", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		http.Error(w, "Expected one JSON object", http.StatusBadRequest)
		return
	}
	s.seeTurnEnd(conversationID, request.SequenceID)
	w.WriteHeader(http.StatusNoContent)
}
