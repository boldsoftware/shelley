package server

import (
	"context"
	"net/http"
	"time"
)

// workspaceModelRefreshInterval is how often Shelley in workspace mode
// rediscovers its model catalog unasked, so the Assistant's default model
// follows the integration's preferred model as the owner's LLM access or
// plan changes. A conversation that picked its own model keeps it.
const workspaceModelRefreshInterval = time.Hour

// It runs until done is closed.
func (s *Server) workspaceModelRefreshRoutine(done <-chan struct{}) {
	ticker := time.NewTicker(workspaceModelRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if !s.workspaceMode() {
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
