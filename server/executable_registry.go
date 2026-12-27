package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

const executableRegistryKey = "executable_tools_registry"

var (
	errExecutableGrant            = errors.New("invalid executable tool grant")
	errExecutableRegistry         = errors.New("invalid executable registry")
	errExecutableRegistryConflict = errors.New("executable tools changed; reload before saving")
)

func executableRegistryRevision(defs []claudetool.ExecutableTool) (string, error) {
	value, err := json.Marshal(defs)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(value)), nil
}

type executableReceipt struct {
	Tool     claudetool.ExecutableTool  `json:"tool"`
	Expires  int64                      `json:"expires"`
	Previous *claudetool.ExecutableTool `json:"previous,omitempty"`
	Revision *uint64                    `json:"revision,omitempty"`
}

func (s *Server) receiptKey() ([]byte, error) {
	s.executableReceiptOnce.Do(func() {
		_, s.executableReceiptErr = rand.Read(s.executableReceiptKey[:])
	})
	return s.executableReceiptKey[:], s.executableReceiptErr
}

func (s *Server) signExecutableReceipt(def claudetool.ExecutableTool, previous *claudetool.ExecutableTool, revision *uint64) (string, error) {
	key, err := s.receiptKey()
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(executableReceipt{Tool: def, Previous: previous, Revision: revision, Expires: time.Now().Add(time.Hour).Unix()})
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func (s *Server) readExecutableReceipt(receipt string) (executableReceipt, error) {
	var result executableReceipt
	key, err := s.receiptKey()
	if err != nil {
		return result, err
	}
	parts := strings.Split(receipt, ".")
	if len(parts) != 2 {
		return result, errExecutableRegistry
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(parts[0]))
	if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
		return result, errExecutableRegistry
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(payload, &result) != nil || time.Now().Unix() >= result.Expires {
		return result, errExecutableRegistry
	}
	if err := claudetool.ValidateExecutableTools([]claudetool.ExecutableTool{result.Tool}); err != nil {
		return result, fmt.Errorf("%w: %v", errExecutableRegistry, err)
	}
	return result, nil
}

func readExecutableRegistry(ctx context.Context, q *generated.Queries) ([]claudetool.ExecutableTool, error) {
	value, err := q.GetSetting(ctx, executableRegistryKey)
	if errors.Is(err, sql.ErrNoRows) {
		return []claudetool.ExecutableTool{}, nil
	}
	if err != nil {
		return nil, err
	}
	var defs []claudetool.ExecutableTool
	if err := json.Unmarshal([]byte(value), &defs); err != nil {
		return nil, err
	}
	if defs == nil {
		defs = []claudetool.ExecutableTool{}
	}
	return defs, nil
}

func (s *Server) executableTools(ctx context.Context) (defs []claudetool.ExecutableTool, err error) {
	err = s.db.Queries(ctx, func(q *generated.Queries) error { var e error; defs, e = readExecutableRegistry(ctx, q); return e })
	return defs, err
}

func executableToolProblem(d claudetool.ExecutableTool) string {
	if err := claudetool.ValidateExecutableTools([]claudetool.ExecutableTool{d}); err != nil {
		return err.Error()
	}
	info, err := os.Stat(d.Path)
	if err != nil {
		return err.Error()
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "not an executable file"
	}
	return ""
}

func (s *Server) validateExecutableGrants(ctx context.Context, q *generated.Queries, names, existing []string, base string) error {
	defs, err := readExecutableRegistry(ctx, q)
	if err != nil {
		return err
	}
	revision, err := executableRegistryRevision(defs)
	if err != nil {
		return err
	}
	if base != revision {
		return errExecutableRegistryConflict
	}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return fmt.Errorf("%w: %q", errExecutableGrant, name)
		}
		seen[name] = true
		if slices.Contains(existing, name) {
			continue
		}
		i := slices.IndexFunc(defs, func(d claudetool.ExecutableTool) bool { return d.Name == name })
		if i < 0 || executableToolProblem(defs[i]) != "" {
			return fmt.Errorf("%w: %q", errExecutableGrant, name)
		}
	}
	return nil
}

func (s *Server) handleSetProfileExecutableTool(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Tool     string `json:"tool"`
		On       *bool  `json:"on"`
		Revision string `json:"executable_registry_revision"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.Tool == "" || body.On == nil {
		http.Error(w, "tool and on are required", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	name := r.PathValue("name")
	var grants []string
	err := s.db.QueriesTx(ctx, func(q *generated.Queries) error {
		row, err := q.GetProfile(ctx, name)
		if err != nil {
			return err
		}
		profile, err := profileFromRow(row)
		if err != nil {
			return err
		}
		grants = profile.EnabledExecutableTools
		if slices.Contains(grants, body.Tool) == *body.On {
			return nil
		}
		if *body.On {
			grants = append(slices.Clone(grants), body.Tool)
			if err := s.validateExecutableGrants(ctx, q, grants, profile.EnabledExecutableTools, body.Revision); err != nil {
				return err
			}
		} else {
			grants = slices.DeleteFunc(grants, func(tool string) bool { return tool == body.Tool })
		}
		value, err := json.Marshal(grants)
		if err != nil {
			return err
		}
		return q.SetProfileExecutableTools(ctx, generated.SetProfileExecutableToolsParams{Name: name, Tools: string(value)})
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, fmt.Sprintf("profile %q not found", name), http.StatusNotFound)
	case errors.Is(err, errExecutableRegistryConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, errExecutableGrant):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		s.internalError(w, "Set profile executable tool", err)
	default:
		writeJSON(w, http.StatusOK, grants)
	}
}

func (s *Server) handleGetExecutableTools(w http.ResponseWriter, r *http.Request) {
	defs, err := s.executableTools(r.Context())
	if err != nil {
		s.internalError(w, "Load executable tools", err)
		return
	}
	revision, err := executableRegistryRevision(defs)
	if err != nil {
		s.internalError(w, "Hash executable tools", err)
		return
	}
	unavailable := make(map[string]string)
	for _, d := range defs {
		if executableToolProblem(d) != "" {
			unavailable[d.Name] = "Unavailable. Check the file and its execute permission at the registered path."
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tools": defs, "revision": revision, "unavailable": unavailable,
		"reserved_names": claudetool.ReservedExecutableNames(),
	})
}

func (s *Server) handleExecutableHelp(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string  `json:"path"`
		Name *string `json:"name"`
		Hint string  `json:"hint"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	registered, err := s.executableTools(r.Context())
	if err != nil {
		s.internalError(w, "Read executable tools", err)
		return
	}
	var name string
	if body.Name == nil {
		name = claudetool.SuggestExecutableName(body.Path, registered)
	} else {
		name = *body.Name
		for _, tool := range registered {
			if tool.Name == name {
				http.Error(w, fmt.Sprintf("tool %q already registered for %s", name, tool.Path), http.StatusBadRequest)
				return
			}
		}
	}
	def, err := claudetool.HelpExecutable(r.Context(), body.Path, name, body.Hint)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.writeExecutablePreview(w, def, nil, nil)
}

func (s *Server) writeExecutablePreview(w http.ResponseWriter, def claudetool.ExecutableTool, previous *claudetool.ExecutableTool, revision *uint64) {
	receipt, err := s.signExecutableReceipt(def, previous, revision)
	if err != nil {
		s.internalError(w, "Create executable receipt", err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		claudetool.ExecutableTool
		Receipt string `json:"receipt"`
	}{def, receipt})
}

func (s *Server) handlePutExecutableTools(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BaseRevision string   `json:"base_revision"`
		Keep         []string `json:"keep"`
		Receipts     []string `json:"receipts"`
		Registration *struct {
			Name string `json:"name"`
			Hint string `json:"hint"`
		} `json:"registration"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.Registration != nil && len(body.Receipts) != 1 {
		http.Error(w, "registration requires one help preview", http.StatusBadRequest)
		return
	}
	if body.BaseRevision == "" {
		http.Error(w, "base_revision is required", http.StatusBadRequest)
		return
	}
	s.executableRegistryMu.Lock()
	defer s.executableRegistryMu.Unlock()
	defs := []claudetool.ExecutableTool{}
	err := s.db.QueriesTx(r.Context(), func(q *generated.Queries) error {
		old, err := readExecutableRegistry(r.Context(), q)
		if err != nil {
			return err
		}
		revision, err := executableRegistryRevision(old)
		if err != nil {
			return err
		}
		if revision != body.BaseRevision {
			return errExecutableRegistryConflict
		}
		seen := map[string]bool{}
		for _, name := range body.Keep {
			i := slices.IndexFunc(old, func(d claudetool.ExecutableTool) bool { return d.Name == name })
			if i < 0 || seen[name] {
				return fmt.Errorf("%w: unknown or duplicate tool %q", errExecutableRegistry, name)
			}
			seen[name] = true
			defs = append(defs, old[i])
		}
		for _, receipt := range body.Receipts {
			review, err := s.readExecutableReceipt(receipt)
			if err != nil {
				return err
			}
			def := review.Tool
			if meta := body.Registration; meta != nil {
				if review.Previous != nil {
					return fmt.Errorf("%w: cannot rename a registered tool", errExecutableRegistry)
				}
				def.Name, def.Hint = meta.Name, strings.TrimSpace(meta.Hint)
			}
			if problem := executableToolProblem(def); problem != "" {
				return fmt.Errorf("%w: %s", errExecutableRegistry, problem)
			}
			i := slices.IndexFunc(old, func(d claudetool.ExecutableTool) bool { return d.Name == def.Name })
			if review.Previous == nil {
				if i >= 0 {
					return fmt.Errorf("%w: tool %q already exists", errExecutableRegistry, def.Name)
				}
			} else if review.Revision == nil || *review.Revision != s.executableRegistryRev || i < 0 || !reflect.DeepEqual(old[i], *review.Previous) || def.Name != review.Previous.Name || def.Path != review.Previous.Path {
				return fmt.Errorf("%w: tool %q changed since preview", errExecutableRegistry, def.Name)
			}
			if seen[def.Name] {
				return fmt.Errorf("%w: duplicate tool %q", errExecutableRegistry, def.Name)
			}
			seen[def.Name] = true
			defs = append(defs, def)
		}
		value, err := json.Marshal(defs)
		if err != nil {
			return err
		}
		rows, err := q.ListProfiles(r.Context())
		if err != nil {
			return err
		}
		for _, row := range rows {
			var stored storedProfile
			if err := json.Unmarshal([]byte(row.Settings), &stored); err != nil {
				return err
			}
			names := slices.DeleteFunc(slices.Clone(stored.EnabledExecutableTools), func(name string) bool {
				return !slices.ContainsFunc(defs, func(d claudetool.ExecutableTool) bool { return d.Name == name })
			})
			if reflect.DeepEqual(names, stored.EnabledExecutableTools) {
				continue
			}
			b, err := json.Marshal(names)
			if err != nil {
				return err
			}
			if err := q.SetProfileExecutableTools(r.Context(), generated.SetProfileExecutableToolsParams{Name: row.Name, Tools: string(b)}); err != nil {
				return err
			}
		}
		return q.SetSetting(r.Context(), generated.SetSettingParams{Key: executableRegistryKey, Value: string(value)})
	})
	if err != nil {
		if errors.Is(err, errExecutableRegistryConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if errors.Is(err, errExecutableRegistry) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.internalError(w, "Save executable tools", err)
		return
	}
	s.executableRegistryRev++
	writeJSON(w, http.StatusOK, defs)
}

// Preview help without approving changes. The receipt binds the previous definition.
func (s *Server) handleRefreshExecutableTool(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	s.executableRegistryMu.Lock()
	defs, err := s.executableTools(r.Context())
	rev := s.executableRegistryRev
	s.executableRegistryMu.Unlock()
	if err != nil {
		s.internalError(w, "Refresh executable tool", err)
		return
	}
	i := slices.IndexFunc(defs, func(d claudetool.ExecutableTool) bool { return d.Name == body.Name })
	if i < 0 {
		http.Error(w, "executable tool not found", http.StatusNotFound)
		return
	}
	old := defs[i]
	if executableToolProblem(old) != "" {
		http.Error(w, "check the registered file and its execute permission", http.StatusBadRequest)
		return
	}
	def, err := claudetool.HelpExecutable(r.Context(), old.Path, old.Name, old.Hint)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.writeExecutablePreview(w, def, &old, &rev)
}

func (s *Server) handleSetExecutableHint(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BaseRevision string `json:"base_revision"`
		Hint         string `json:"hint"`
	}
	if !decodeStrict(w, r, &body) {
		return
	}
	if body.BaseRevision == "" {
		http.Error(w, "base_revision is required", http.StatusBadRequest)
		return
	}
	name := r.PathValue("name")
	s.executableRegistryMu.Lock()
	defer s.executableRegistryMu.Unlock()
	var updated claudetool.ExecutableTool
	var nextRevision string
	err := s.db.QueriesTx(r.Context(), func(q *generated.Queries) error {
		defs, err := readExecutableRegistry(r.Context(), q)
		if err != nil {
			return err
		}
		revision, err := executableRegistryRevision(defs)
		if err != nil {
			return err
		}
		if revision != body.BaseRevision {
			return errExecutableRegistryConflict
		}
		i := slices.IndexFunc(defs, func(d claudetool.ExecutableTool) bool { return d.Name == name })
		if i < 0 {
			return sql.ErrNoRows
		}
		trimmed := strings.TrimSpace(body.Hint)
		if defs[i].Hint == trimmed {
			updated = defs[i]
			nextRevision = revision
			return nil
		}
		defs[i].Hint = trimmed
		updated = defs[i]
		value, err := json.Marshal(defs)
		if err != nil {
			return err
		}
		nextRevision, err = executableRegistryRevision(defs)
		if err != nil {
			return err
		}
		return q.SetSetting(r.Context(), generated.SetSettingParams{Key: executableRegistryKey, Value: string(value)})
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "executable tool not found", http.StatusNotFound)
	case errors.Is(err, errExecutableRegistryConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.internalError(w, "Save executable tool hint", err)
	default:
		if nextRevision != body.BaseRevision {
			s.executableRegistryRev++
		}
		writeJSON(w, http.StatusOK, map[string]any{"tool": updated, "revision": nextRevision})
	}
}

// Recheck the current grant and definition when a model calls a previously advertised tool.
func (s *Server) guardExecutableTools(tools []*llm.Tool, profile string, defs []claudetool.ExecutableTool) {
	for _, tool := range tools {
		i := slices.IndexFunc(defs, func(d claudetool.ExecutableTool) bool { return d.Name == tool.Name })
		if i < 0 {
			continue
		}
		expected, run := defs[i], tool.Run
		tool.Run = func(ctx context.Context, input json.RawMessage) llm.ToolOut {
			current, err := s.profileExecutableTools(ctx, profile)
			if err != nil {
				return llm.ToolOut{Error: err}
			}
			i := slices.IndexFunc(current, func(d claudetool.ExecutableTool) bool { return d.Name == expected.Name })
			if i < 0 {
				return llm.ToolOut{Error: fmt.Errorf("executable tool %q is no longer granted", expected.Name)}
			}
			// Hint edits only affect instructions for future turns.
			if current[i].Path != expected.Path || current[i].Help != expected.Help {
				return llm.ToolOut{Error: fmt.Errorf("executable tool %q definition has changed", expected.Name)}
			}
			return run(ctx, input)
		}
	}
}
