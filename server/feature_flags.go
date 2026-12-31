package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"shelley.exe.dev/db"
	"shelley.exe.dev/featureflags"
)

// FeatureFlagDTO is the API shape: the static registry entry plus an optional
// override (raw JSON string). Unknown overrides in the DB are silently skipped.
type FeatureFlagDTO struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Default     any    `json:"default"`
	// Override is the JSON-encoded override value, or nil if no override is set.
	// Sent as a json.RawMessage so the client receives the value (not a string).
	Override *json.RawMessage `json:"override,omitempty"`
}

func (s *Server) handleGetFeatureFlags(w http.ResponseWriter, r *http.Request) {
	overrides, err := s.db.GetAllFeatureFlagOverrides(r.Context())
	if err != nil {
		s.internalError(w, "Failed to get feature flags", err)
		return
	}
	flags := featureflags.All()
	out := make([]FeatureFlagDTO, 0, len(flags))
	for _, f := range flags {
		dto := FeatureFlagDTO{Name: f.Name, Description: f.Description, Default: f.Default}
		if raw, ok := overrides[f.Name]; ok {
			m := json.RawMessage(raw)
			dto.Override = &m
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSetFeatureFlag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if !featureflags.Known(req.Name) {
		http.Error(w, fmt.Sprintf("Unknown feature flag: %s", req.Name), http.StatusBadRequest)
		return
	}
	if len(req.Value) == 0 {
		http.Error(w, "value is required (use DELETE to clear)", http.StatusBadRequest)
		return
	}
	// Validate the bytes are valid JSON by round-tripping through any.
	var dummy any
	if err := json.Unmarshal(req.Value, &dummy); err != nil {
		http.Error(w, fmt.Sprintf("value must be valid JSON: %v", err), http.StatusBadRequest)
		return
	}
	if err := s.db.SetFeatureFlagOverride(r.Context(), req.Name, string(req.Value)); err != nil {
		s.internalError(w, "Failed to set feature flag", err, "name", req.Name)
		return
	}
	if err := s.featureFlagChanged(r.Context(), req.Name); err != nil {
		s.internalError(w, "Failed to apply feature flag", err, "name", req.Name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDeleteFeatureFlag(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	// Allow deletion of unknown names too (cleans up stale rows).
	if err := s.db.DeleteFeatureFlagOverride(r.Context(), req.Name); err != nil {
		s.internalError(w, "Failed to delete feature flag", err, "name", req.Name)
		return
	}
	if err := s.featureFlagChanged(r.Context(), req.Name); err != nil {
		s.internalError(w, "Failed to apply feature flag", err, "name", req.Name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// featureFlagChanged applies a change of the named flag to what runs.
func (s *Server) featureFlagChanged(ctx context.Context, name string) error {
	if name == FlagChatSpecificGraphs.Name {
		on, err := s.flagOn(ctx, FlagChatSpecificGraphs)
		s.chatSpecificGraphsEnabled.Store(on)
		if !on {
			s.graphs.Lock()
			clear(s.graphs.entries)
			s.graphs.Unlock()
		}
		return err
	}
	if name == db.WorkspaceFlag {
		return s.workspaceFlagChanged(ctx)
	}
	return nil
}
