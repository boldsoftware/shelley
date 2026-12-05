package test

import (
	"net/http"
	"sync/atomic"
	"testing"
)

func TestE2EModelDiscoveryFailureIsNotSetup(t *testing.T) {
	e2e(t, useful(0), `Navigate to /new. Model discovery was incomplete. Wait for automatic discovery to finish: the page offers "Refresh model list" but does not show the "Add Model" action or "Run one of these to fix it:". Click the button named "Refresh model list". The empty catalog is now confirmed: the button "Add Model" should appear.`, func(s *shelley) {
		modelProvidersNoModels(s, `, model_discovery_incomplete: true, model_setup_hint: "add_model"`)
		s.route("/api/models", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Shelley-Model-Discovery-Incomplete", "true")
			writeJSON(w, []any{})
		})
		var refreshes atomic.Int32
		s.route("/api/models/refresh", func(w http.ResponseWriter, r *http.Request) {
			if refreshes.Add(1) == 1 {
				w.Header().Set("X-Shelley-Model-Discovery-Incomplete", "true")
			}
			writeJSON(w, []any{})
		})
	})
}

func TestE2EUnavailableModelsOpenSettings(t *testing.T) {
	e2e(t, useful(0), `Navigate to /new. The server lists one configured model that is not ready. The chat says "No models are available from your current setup." Click the button named "Open model settings". A dialog titled "Manage Models" must open rather than retrying discovery or opening the Add Model form.`, func(s *shelley) {
		s.route("/api/models", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, []any{map[string]any{"id": "waiting-model", "source": "custom", "ready": false}})
		})
	})
}
