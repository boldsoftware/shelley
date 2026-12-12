package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/db"
)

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
