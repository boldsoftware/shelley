package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

func TestPromptRefreshNotice(t *testing.T) {
	const skills = "<skills>\n<available_skills>\n<skill><name>local</name><activate>read local</activate></skill>\n</available_skills>\n</skills>"
	const guidance = "<guidance>\nprivate instructions\n</guidance>\n"
	const servers = "<mcp_servers>\n- local\n</mcp_servers>"
	for _, tc := range []struct {
		old, next   string
		idle, build bool
		want        string
	}{
		{skills, "", true, true, "System prompt updated: skills changed"},
		{"", guidance, true, false, "System prompt updated: project instructions changed"},
		{guidance, guidance + servers, false, true, "System prompt updated: MCP servers changed"},
		{"", guidance + skills, true, false, "System prompt updated: skills and project instructions changed"},
		{"old", "new", true, true, "System prompt updated: new Shelley build"},
		{"old", "new", true, false, "System prompt updated after inactivity"},
		{"old", "new", false, false, "System prompt updated"},
	} {
		if got := promptRefreshNotice([]llm.SystemContent{{Text: tc.old}}, tc.next, tc.idle, tc.build); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// promptRefreshConversation is a conversation whose working directory has an
// AGENTS.md the test rewrites, with prompts refreshed after idle.
func promptRefreshConversation(t *testing.T, idle time.Duration) (*compactTestConversation, string) {
	t.Helper()
	c := newCompactTestConversation(t, db.ConversationOptions{})
	c.srv.promptRefreshIdle = idle
	dir := t.TempDir()
	if err := c.database.UpdateConversationCwd(t.Context(), c.id, dir); err != nil {
		t.Fatal(err)
	}
	return c, filepath.Join(dir, "AGENTS.md")
}

func (c *compactTestConversation) lastSystem() string {
	c.t.Helper()
	req := c.ps.GetLastRequest()
	if len(req.System) != 1 {
		c.t.Fatalf("system = %+v", req.System)
	}
	return req.System[0].Text
}

// promptRows counts the stored system prompts and the markers announcing a
// new one.
func (c *compactTestConversation) promptRows() (prompts, markers int) {
	for _, m := range listMessages(c.t, c.database, c.id) {
		switch {
		case m.Type == string(db.MessageTypeSystem):
			prompts++
		case m.Type == string(db.MessageTypeModelChange) && m.UserData != nil &&
			strings.Contains(*m.UserData, `"system_prompt_changed":true`):
			// A refresh marker explains itself in its text, which the UI
			// shows in place of the settings-change chips.
			if !strings.Contains(*m.UserData, `"prompt_refresh":true`) {
				c.t.Fatalf("refresh marker without prompt_refresh: %s", *m.UserData)
			}
			markers++
		}
	}
	return prompts, markers
}

// TestIdleTurnRefreshesSystemPrompt: a turn that starts after the
// conversation sat idle long enough for the prompt cache to expire renders
// the system prompt afresh, and stores it, with a marker, only if it differs.
func TestIdleTurnRefreshesSystemPrompt(t *testing.T) {
	t.Parallel()
	c, agentsMD := promptRefreshConversation(t, time.Nanosecond)
	c.turn("hello")
	if p, m := c.promptRows(); p != 1 || m != 0 {
		t.Fatalf("after first turn: %d prompts, %d markers", p, m)
	}
	// Unchanged: nothing is stored.
	c.turn("echo: SAME")
	if p, m := c.promptRows(); p != 1 || m != 0 {
		t.Fatalf("unchanged prompt stored again: %d prompts, %d markers", p, m)
	}
	if err := os.WriteFile(agentsMD, []byte("FRESH_GUIDANCE"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.turn("echo: AFTER")
	if !strings.Contains(c.lastSystem(), "FRESH_GUIDANCE") {
		t.Fatalf("idle turn kept the old system prompt:\n%s", c.lastSystem())
	}
	if p, m := c.promptRows(); p != 2 || m != 1 {
		t.Fatalf("after refresh: %d prompts, %d markers", p, m)
	}
	// The marker is the user's, not the model's.
	for _, msg := range c.ps.GetLastRequest().Messages {
		for _, content := range msg.Content {
			if strings.Contains(content.Text, "System prompt updated") {
				t.Fatalf("marker sent to the model: %+v", msg)
			}
		}
	}
	// A loop rebuilt from the database keeps it.
	manager, err := c.srv.getOrCreateConversationManager(t.Context(), c.id, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.ResetLoop()
	c.turn("echo: REBUILT")
	if !strings.Contains(c.lastSystem(), "FRESH_GUIDANCE") {
		t.Fatal("rebuilt loop lost the fresh system prompt")
	}
	if p, m := c.promptRows(); p != 2 || m != 1 {
		t.Fatalf("after rebuild: %d prompts, %d markers", p, m)
	}
}

// TestWarmTurnKeepsSystemPrompt: while the prompt cache may still be warm,
// the next turn keeps the stored system prompt, so it reads the cache.
func TestWarmTurnKeepsSystemPrompt(t *testing.T) {
	t.Parallel()
	c, agentsMD := promptRefreshConversation(t, 0)
	c.turn("hello")
	if err := os.WriteFile(agentsMD, []byte("FRESH_GUIDANCE"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.turn("echo: WARM")
	if strings.Contains(c.lastSystem(), "FRESH_GUIDANCE") {
		t.Fatalf("warm turn changed the system prompt:\n%s", c.lastSystem())
	}
	if p, m := c.promptRows(); p != 1 || m != 0 {
		t.Fatalf("warm turn stored a prompt: %d prompts, %d markers", p, m)
	}
}

// reinstall replaces c's server with one of another build on the same
// database, as installing a new Shelley does.
func (c *compactTestConversation) reinstall(build string) {
	c.t.Helper()
	srv := NewServer(c.database, &twoModelLLMManager{service: c.ps},
		claudetool.ToolSetConfig{EnableBrowser: false},
		slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelWarn})),
		false, "model-a", "")
	srv.hooksDir = c.t.TempDir()
	srv.build = build
	c.srv = srv
}

// TestReinstallRefreshesSystemPrompt: the first turn after Shelley is
// reinstalled renders the system prompt afresh, even with a warm cache, and
// stores it only if it differs.
func TestReinstallRefreshesSystemPrompt(t *testing.T) {
	t.Parallel()
	c, agentsMD := promptRefreshConversation(t, 0)
	c.reinstall("build-a")
	c.turn("hello")
	if err := os.WriteFile(agentsMD, []byte("FRESH_GUIDANCE"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.turn("echo: SAME BUILD")
	if p, m := c.promptRows(); p != 1 || m != 0 {
		t.Fatalf("same build refreshed the prompt: %d prompts, %d markers", p, m)
	}
	c.reinstall("build-b")
	c.turn("echo: NEW BUILD")
	if !strings.Contains(c.lastSystem(), "FRESH_GUIDANCE") {
		t.Fatalf("turn after reinstall kept the old system prompt:\n%s", c.lastSystem())
	}
	if p, m := c.promptRows(); p != 2 || m != 1 {
		t.Fatalf("after reinstall: %d prompts, %d markers", p, m)
	}
	var latest string
	for _, m := range listMessages(t, c.database, c.id) {
		if m.Type == string(db.MessageTypeSystem) && m.UserData != nil {
			latest = *m.UserData
		}
	}
	if !strings.Contains(latest, `"shelley_build":"build-b"`) {
		t.Fatalf("latest prompt's user data = %s", latest)
	}
	// A reinstall that changes nothing in the prompt stores nothing.
	c.reinstall("build-c")
	c.turn("echo: UNCHANGED")
	if p, m := c.promptRows(); p != 2 || m != 1 {
		t.Fatalf("unchanged prompt stored after reinstall: %d prompts, %d markers", p, m)
	}
}
