package server

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/version"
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

// shelleyBuild identifies a Shelley build: a reinstall changes it.
func shelleyBuild(info version.Info) string {
	return strings.Join([]string{info.Version, info.Tag, info.Commit}, " ")
}

func (s *Server) buildOrEmpty() string {
	if s == nil {
		return ""
	}
	return s.build
}

// systemPromptUserData is a stored system prompt's user data.
type systemPromptUserData struct {
	InitialDir string `json:"initial_dir"`
	// ShelleyBuild is the build that rendered it (see shelleyBuild).
	ShelleyBuild string `json:"shelley_build,omitempty"`
}

// promptDiffers reports whether prompt differs from system, the prompt in
// effect.
func promptDiffers(system []llm.SystemContent, prompt renderedSystemPrompt) bool {
	return prompt.text != "" && !(len(system) == 1 && system[0].Text == prompt.text)
}

// latestPromptBuild returns the build that rendered the latest system prompt
// in rows, or "" if unknown.
func latestPromptBuild(rows []generated.Message) string {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].Type != string(db.MessageTypeSystem) {
			continue
		}
		var data systemPromptUserData
		if rows[i].UserData != nil {
			_ = json.Unmarshal([]byte(*rows[i].UserData), &data)
		}
		return data.ShelleyBuild
	}
	return ""
}

// refreshSystemPrompt brings the system prompt up to date at the start of a
// turn, when the built-in template, AGENTS.md, skills, or integrations may
// have changed since it was rendered: after Shelley was reinstalled, and
// after the conversation sat idle long enough for its prompt cache to
// expire. It stores the new prompt, with a marker saying so, only if it
// differs, and then drops the loop, which holds the old one. The caller holds
// loopLifecycleMu. A conversation mid-turn, or with nothing in it yet, is left
// alone.
//
// A new prompt after a reinstall costs a full cache write if the cache was
// warm; but a reinstall that changes the tools has already invalidated it.
func (cm *ConversationManager) refreshSystemPrompt(ctx context.Context) error {
	cm.mu.Lock()
	role, working, events := cm.role, cm.agentWorking, cm.hasConversationEvents
	opts := cm.conversationOptions
	buildChecked := cm.promptBuildChecked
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
	idle := time.Since(conv.UpdatedAt)
	stale := idle >= cm.server.promptRefreshIdleOrDefault()+time.Duration(opts.CacheKeepWarmMinutes)*time.Minute
	if !stale && buildChecked {
		return nil
	}
	rows, err := cm.db.ListMessagesForContext(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	previousBuild := latestPromptBuild(rows)
	reinstalled := previousBuild != cm.server.buildOrEmpty()
	if !stale && !reinstalled {
		cm.setPromptBuildChecked()
		return nil
	}
	_, system, err := cm.partitionMessages(rows)
	if err != nil || len(system) == 0 {
		return err
	}
	prompt, err := cm.renderSystemPrompt(ctx, opts)
	if err != nil {
		return err
	}
	cm.setPromptBuildChecked()
	if !promptDiffers(system, prompt) {
		return nil
	}
	stored, err := cm.storeSystemPrompt(ctx, prompt)
	if err != nil {
		return err
	}
	if l != nil {
		cm.discardUnstartedLoopLocked(l)
	}
	cm.logger.Info("Refreshed system prompt", "idle", idle.Round(time.Second), "reinstalled", reinstalled)
	text := promptRefreshNotice(system, prompt.text, stale, reinstalled && previousBuild != "")
	return cm.recordSettingsChange(ctx, stored, &ModelChangeUserData{SystemPromptChanged: true, PromptRefresh: true, Text: text})
}

func promptRefreshNotice(system []llm.SystemContent, next string, idle, newBuild bool) string {
	text := "System prompt updated"

	if len(system) == 1 {
		prev := system[0].Text
		var changes []string
		before, oldErr := parsePromptSkills(prev)
		after, newErr := parsePromptSkills(next)
		if oldErr == nil && newErr == nil && !reflect.DeepEqual(before, after) {
			changes = append(changes, "skills")
		}
		if promptSection(prev, "guidance") != promptSection(next, "guidance") {
			changes = append(changes, "project instructions")
		}
		if promptSection(prev, "mcp_servers") != promptSection(next, "mcp_servers") {
			changes = append(changes, "MCP servers")
		}
		if len(changes) > 0 {
			return text + ": " + strings.Join(changes, " and ") + " changed"
		}
	}
	if newBuild {
		return text + ": new Shelley build"
	}
	if idle {
		return text + " after inactivity"
	}
	return text
}

func promptSection(prompt, tag string) string {
	_, rest, _ := strings.Cut(prompt, "<"+tag+">\n")
	body, _, _ := strings.Cut(rest, "\n</"+tag+">")
	return body
}

func (cm *ConversationManager) setPromptBuildChecked() {
	cm.mu.Lock()
	cm.promptBuildChecked = true
	cm.mu.Unlock()
}
