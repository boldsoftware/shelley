package server

import (
	"context"
	"time"

	"shelley.exe.dev/llm"
)

// defaultPromptRefreshIdle is how long a conversation sits idle before its
// next turn renders the system prompt afresh. By then every provider's prompt
// cache has expired (Anthropic's lasts 5 minutes, OpenAI's up to an hour), so
// a new prompt costs nothing the turn doesn't pay anyway: it rewrites the
// whole context to the cache either way.
const defaultPromptRefreshIdle = time.Hour

func (s *Server) promptRefreshIdleOrDefault() time.Duration {
	if s != nil && s.promptRefreshIdle > 0 {
		return s.promptRefreshIdle
	}
	return defaultPromptRefreshIdle
}

// promptDiffers reports whether prompt differs from system, the prompt in
// effect.
func promptDiffers(system []llm.SystemContent, prompt renderedSystemPrompt) bool {
	return prompt.text != "" && !(len(system) == 1 && system[0].Text == prompt.text)
}

// refreshIdleSystemPrompt brings the system prompt up to date, at the start
// of a turn in a conversation that sat idle long enough for its prompt cache
// to expire: the built-in template, AGENTS.md, skills, and integrations may
// have changed since it was rendered. It stores the new prompt, with a marker
// saying so, only if it differs, and then drops the loop, which holds the old
// one. The caller holds loopLifecycleMu. A conversation mid-turn, or with
// nothing in it yet, is left alone.
func (cm *ConversationManager) refreshIdleSystemPrompt(ctx context.Context) error {
	cm.mu.Lock()
	role, working, events := cm.role, cm.agentWorking, cm.hasConversationEvents
	opts := cm.conversationOptions
	l := cm.loop
	cm.mu.Unlock()
	if (role != roleTopLevel && role != roleSubagent) || working || !events {
		return nil
	}
	conv, err := cm.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	// Cache warming keeps the cache alive past the last message.
	idle := cm.server.promptRefreshIdleOrDefault() + time.Duration(opts.CacheKeepWarmMinutes)*time.Minute
	if time.Since(conv.UpdatedAt) < idle {
		return nil
	}
	rows, err := cm.db.ListMessagesForContext(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	_, system, err := cm.partitionMessages(rows)
	if err != nil || len(system) == 0 {
		return err
	}
	prompt, err := cm.renderSystemPrompt(ctx, opts)
	if err != nil || !promptDiffers(system, prompt) {
		return err
	}
	stored, err := cm.storeSystemPrompt(ctx, prompt)
	if err != nil {
		return err
	}
	if l != nil {
		cm.discardUnstartedLoopLocked(l)
	}
	cm.logger.Info("Refreshed system prompt after idle", "idle", time.Since(conv.UpdatedAt).Round(time.Second))
	return cm.recordSettingsChange(ctx, stored, &ModelChangeUserData{SystemPromptChanged: true, Text: "System prompt updated."})
}
