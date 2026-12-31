package server

import (
	"context"
	"net/http"
	"time"
)

// modelRefreshInterval is how often a Shelley with an Assistant, which
// keeps running for a long time, rediscovers its model catalog unasked, so
// the Assistant's default model follows the integration's preferred model
// as the owner's LLM access or plan changes. A conversation that picked its own model keeps it.
const modelRefreshInterval = time.Hour

// It runs until done is closed.
func (s *Server) modelRefreshRoutine(done <-chan struct{}) {
	ticker := time.NewTicker(modelRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if id, err := s.assistantID(context.Background()); err != nil || id == "" {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			_, _, status, err := s.refreshModels(ctx)
			cancel()
			if err != nil && status != http.StatusNotImplemented {
				s.logger.Warn("Periodic model refresh failed", "error", err)
			}
		case <-done:
			return
		}
	}
}
