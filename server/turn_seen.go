package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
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

// holdTurnEnd sends a turn end's pushes after turnSeenGrace, unless
// seeTurnEnd sees the turn end (through seq) first, or a later turn end of
// the conversation replaces it. After the grace, prepare returns the send,
// or nil for none; the turn end stays held while it runs, so it can still be
// seen. viaGateway is whether the notify gateway is among the pushes. The
// turn end stops being owed as its pushes are held, so whatever overtakes it
// finds one or the other: holdTurnEnd reports whether owed was still owed,
// and holds nothing if not. Nor does it if a client saw the turn end while
// it was owed for its verdict; after a wait on work, the pushes say more
// than that client saw: that the conversation went idle.
func (s *Server) holdTurnEnd(conversationID string, seq int64, owed *owedTurnEnd, viaGateway bool, prepare func() func()) bool {
	held := &heldTurnEnd{seq: seq}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owedTurnEnds[conversationID] != owed {
		return false
	}
	delete(s.owedTurnEnds, conversationID)
	if prev := s.heldTurnEnds[conversationID]; prev != nil {
		prev.timer.Stop()
		delete(s.heldTurnEnds, conversationID)
	}
	if owed.seen != 0 && owed.seen >= seq && !owed.waited {
		return true
	}
	s.heldTurnEnds[conversationID] = held
	held.timer = time.AfterFunc(turnSeenGrace, func() {
		send := prepare()
		s.mu.Lock()
		due := s.heldTurnEnds[conversationID] == held
		if due {
			delete(s.heldTurnEnds, conversationID)
		}
		if due && send != nil && viaGateway {
			// Marked before sending, so a message racing the push still clears it.
			s.exePushed[conversationID] = seq
		}
		s.mu.Unlock()
		if due && send != nil {
			send()
		}
	})
	return true
}

// forgetTurnEnd drops what was to be said of conversationID's last turn end,
// and takes back what was: the conversation started over.
func (s *Server) forgetTurnEnd(conversationID string) {
	s.mu.Lock()
	delete(s.owedTurnEnds, conversationID)
	delete(s.judgingTurnEnds, conversationID)
	s.mu.Unlock()
	s.seeTurnEnd(conversationID, math.MaxInt64)
}

// seeTurnEnd records that the user saw conversationID through sequence_id
// seq, or that it moved on past there: a turn end held up to there is not
// pushed, and the conversation's delivered exe.dev pushes ("turn done", ...)
// up to there are cleared, if any went out since the last clear. Gateways
// that predate clears reject the request, which is logged and otherwise
// harmless.
func (s *Server) seeTurnEnd(conversationID string, seq int64) {
	s.mu.Lock()
	if owed := s.owedTurnEnds[conversationID]; owed != nil {
		// Its pushes aren't held yet.
		owed.seen = max(owed.seen, seq)
	}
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
