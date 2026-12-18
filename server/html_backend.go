package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

const (
	maxHTMLBackendStdout = 2 << 20
	maxHTMLBackendStderr = 4 << 10
)

type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.limit - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
			b.overflow = true
		}
	} else if len(p) > 0 {
		b.overflow = true
	}
	return len(p), nil
}

func htmlBackendEnv() []string {
	path := "/usr/local/bin:/usr/bin:/bin"
	if home := os.Getenv("HOME"); home != "" {
		path = filepath.Join(home, ".local", "bin") + ":" + path
	}
	env := []string{"PATH=" + path}
	for _, key := range []string{"HOME", "USER", "TMPDIR", "LANG", "LC_ALL"} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	return env
}

func (s *Server) savedHTMLBackend(ctx context.Context, conversationID, toolID, id string) (*claudetool.HTMLBackend, error) {
	if conversationID == "" || toolID == "" || id == "" {
		return nil, nil
	}
	c, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil || c == nil || !c.UserInitiated || c.ExternalConversationID != nil || c.MovedTo != nil {
		return nil, err
	}
	opts := db.ParseConversationOptions(c.ConversationOptions)
	if !claudetool.IsToolEnabled("bash", opts.ToolOverrides, opts.ToolsDefaultOff || opts.DisableAllTools) {
		return nil, nil
	}
	if _, err := s.db.GetConversationVM(ctx, conversationID); err == nil {
		return nil, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	rows, err := s.db.ListMessages(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	type invocation struct {
		artifactID string
		command    string
	}
	uses := map[string]invocation{}
	seenResults := map[string]bool{}
	latest := map[string]string{}
	var candidate *claudetool.HTMLBackend
	for _, row := range rows {
		if row.LlmData == nil {
			continue
		}
		var msg struct {
			Content []struct {
				Type                    llm.ContentType
				ID, ToolName, ToolUseID string
				ToolInput               json.RawMessage
				ToolError               bool
				Display                 json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(*row.LlmData), &msg); err != nil {
			return nil, err
		}
		for _, part := range msg.Content {
			if row.Type == string(db.MessageTypeAgent) && part.Type == llm.ContentTypeToolUse && part.ID != "" && part.ToolName == "output_html" {
				if _, exists := uses[part.ID]; exists {
					continue
				}
				var input struct {
					ArtifactID string `json:"artifact_id"`
					Backend    string `json:"backend"`
				}
				if err := json.Unmarshal(part.ToolInput, &input); err != nil {
					continue
				}
				uses[part.ID] = invocation{artifactID: input.ArtifactID, command: input.Backend}
			}
			if row.Type == string(db.MessageTypeUser) && part.Type == llm.ContentTypeToolResult && !seenResults[part.ToolUseID] {
				use, ok := uses[part.ToolUseID]
				if !ok {
					continue
				}
				seenResults[part.ToolUseID] = true
				if part.ToolError || len(part.Display) == 0 {
					continue
				}
				var display struct {
					ArtifactID string                  `json:"artifact_id"`
					Backend    *claudetool.HTMLBackend `json:"backend"`
				}
				if err := json.Unmarshal(part.Display, &display); err != nil {
					continue
				}
				artifactID := use.artifactID
				if artifactID == "" && display.Backend != nil {
					artifactID = display.Backend.ArtifactID
				}
				if artifactID != "" {
					latest[artifactID] = part.ToolUseID
				}
				if b := display.Backend; part.ToolUseID == toolID && b != nil && b.ID == id && b.Command == use.command && b.ArtifactID == artifactID && use.command != "" {
					candidate = b
				}
			}
		}
	}
	if candidate != nil && (candidate.ArtifactID == "" || latest[candidate.ArtifactID] == toolID) {
		return candidate, nil
	}
	return nil, nil
}

func (s *Server) htmlBackend(w http.ResponseWriter, r *http.Request) {
	if !s.htmlViewsEnabled(r.Context()) {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ConversationID string          `json:"conversationId"`
		ToolUseID      string          `json:"toolUseId"`
		Backend        string          `json:"backend"`
		Changed        bool            `json:"changed"`
		Input          json.RawMessage `json:"input"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ConversationID == "" || req.ToolUseID == "" || req.Backend == "" {
		http.Error(w, "No matching local HTML backend", http.StatusForbidden)
		return
	}
	if len(req.Input) == 0 {
		http.Error(w, "Expected JSON input", http.StatusBadRequest)
		return
	}
	lockHash := sha256.Sum256([]byte(req.ConversationID))
	lock := &s.htmlBackendLocks[int(lockHash[0])%len(s.htmlBackendLocks)]
	lock.Lock()
	defer lock.Unlock()
	if !s.htmlViewsEnabled(r.Context()) {
		http.NotFound(w, r)
		return
	}
	backend, err := s.savedHTMLBackend(r.Context(), req.ConversationID, req.ToolUseID, req.Backend)
	if err != nil {
		http.Error(w, "Cannot read saved backend", http.StatusInternalServerError)
		return
	}
	if backend == nil {
		http.Error(w, "No matching local HTML backend", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", "-c", backend.Command)
	cmd.Dir = backend.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	cmd.Env = htmlBackendEnv()
	cmd.Stdin = bytes.NewReader(req.Input)
	stdout := &limitedBuffer{limit: maxHTMLBackendStdout}
	stderr := &limitedBuffer{limit: maxHTMLBackendStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	out := stdout.buf.Bytes()
	if err != nil || stdout.overflow || !json.Valid(out) {
		if s.logger != nil {
			s.logger.Warn("HTML backend failed",
				"conversationID", req.ConversationID,
				"toolUseID", req.ToolUseID,
				"error", err,
				"overflow", stdout.overflow,
				"stderr", strings.TrimSpace(stderr.buf.String()),
			)
		}
		http.Error(w, "Backend failed or returned invalid JSON", http.StatusBadGateway)
		return
	}
	// Versions authorize separately but share change notifications.
	identity := backend.ArtifactID
	if identity == "" {
		identity = backend.Dir + "\x00" + backend.Command
	}
	channel := fmt.Sprintf("%x", sha256.Sum256([]byte(req.ConversationID+"\x00"+identity)))
	w.Header().Set("X-Shelley-HTML-Channel", channel)
	if req.Changed && s.streamPub != nil {
		s.streamPub.Broadcast(StreamResponse{HTMLChanged: channel})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(out)
}
