package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/skills"
)

// Auto compaction has its own switch; only -no-tools changes its default.
func applyToolOptions(cfg *claudetool.ToolSetConfig, opts db.ConversationOptions) {
	cfg.DisableAllTools = opts.EffectiveToolsDefaultOff()
	cfg.ToolOverrides = opts.ToolOverrides
	if opts.ToolsDefaultOff && !opts.DisableAllTools && opts.ToolOverrides[claudetool.CompactInPlaceName] == "" {
		cfg.ToolOverrides = maps.Clone(orEmpty(opts.ToolOverrides))
		cfg.ToolOverrides[claudetool.CompactInPlaceName] = "on"
	}
}

// Settings are the user-adjustable configuration of a conversation: its
// model, reasoning, tools, and system prompt. A profile is a named Settings. A
// conversation keeps its own copy, in its model column and options (see
// conversationSettings). Copy-on-write: until the conversation edits its
// copy, it takes the profile's edits at its next turn (see followProfile).
type Settings struct {
	// Model is a model id; "" in a profile means the server's default model.
	Model string `json:"model"`
	// ThinkingLevel is a reasoning level; "" means the model's default.
	ThinkingLevel string `json:"thinking_level"`
	// ToolOverrides maps tool names to "on" or "off". Unlisted tools use
	// their defaults.
	ToolOverrides map[string]string `json:"tool_overrides"`
	// ToolsDefaultOff makes tools without an override disabled.
	ToolsDefaultOff bool `json:"tools_default_off"`
	// CompactNudgeTokens is where the agent is first told its context size
	// while compact_in_place is on; 0 means the default.
	CompactNudgeTokens int `json:"compact_nudge_tokens"`
	// IdleCompactionMinutes is a one-shot idle delay; zero disables it.
	IdleCompactionMinutes int `json:"idle_compaction_minutes"`
	// IdleCompactionPrompt is what the idle nudge asks the agent to keep
	// when compacting; "" adds nothing to the nudge's mechanics.
	IdleCompactionPrompt string `json:"idle_compaction_prompt"`
	// CacheKeepWarmMinutes keeps the prompt cache warm after a successful
	// turn; zero disables it.
	CacheKeepWarmMinutes int `json:"cache_keep_warm_minutes"`
	// SystemPrompt is the text/template of the system prompt; "" means the
	// built-in one.
	SystemPrompt string `json:"system_prompt"`
	// DisableNotifications keeps turn ends from being announced (see
	// announcesTurnEnds).
	DisableNotifications bool `json:"disable_notifications"`
}

// ConversationSettings are a conversation's settings and the profile they
// came from. The profile is a label: the settings may since have been changed,
// or the profile edited.
type ConversationSettings struct {
	Profile string `json:"profile"`
	// Edited reports that Settings differ from Profile's (see
	// db.ConversationOptions.SettingsEdited).
	Edited bool `json:"-"`
	Settings
}

func conversationSettings(conv generated.Conversation) ConversationSettings {
	opts := db.ParseConversationOptions(conv.ConversationOptions)
	return ConversationSettings{
		Profile: opts.Profile,
		Edited:  opts.SettingsEdited,
		Settings: Settings{
			Model:                 derefString(conv.Model),
			ThinkingLevel:         opts.ThinkingLevel,
			ToolOverrides:         orEmpty(opts.ToolOverrides),
			ToolsDefaultOff:       opts.ToolsDefaultOff,
			CompactNudgeTokens:    opts.CompactNudgeTokens,
			IdleCompactionMinutes: opts.IdleCompactionMinutes,
			IdleCompactionPrompt:  opts.IdleCompactionPrompt,
			CacheKeepWarmMinutes:  opts.CacheKeepWarmMinutes,
			SystemPrompt:          opts.SystemPrompt,
			DisableNotifications:  opts.DisableNotifications,
		},
	}
}

// orEmpty returns m, or an empty map if it is nil, so that it encodes as {}.
func orEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

// equal reports whether st and o are the same settings. The default nudge is
// the same however spelled: the UI sends it as 0.
func (st Settings) equal(o Settings) bool {
	return st.Model == o.Model && st.ThinkingLevel == o.ThinkingLevel &&
		st.ToolsDefaultOff == o.ToolsDefaultOff && maps.Equal(st.ToolOverrides, o.ToolOverrides) &&
		st.IdleCompactionMinutes == o.IdleCompactionMinutes && st.IdleCompactionPrompt == o.IdleCompactionPrompt &&
		st.CacheKeepWarmMinutes == o.CacheKeepWarmMinutes &&
		compactNudgeTokens(st.CompactNudgeTokens) == compactNudgeTokens(o.CompactNudgeTokens) && st.SystemPrompt == o.SystemPrompt &&
		st.DisableNotifications == o.DisableNotifications
}

// applyTo stores cs, except the model, in opts.
func (cs ConversationSettings) applyTo(opts *db.ConversationOptions) {
	opts.Profile = cs.Profile
	opts.SettingsEdited = cs.Edited
	opts.ThinkingLevel = cs.ThinkingLevel
	opts.ToolOverrides = cs.ToolOverrides
	opts.ToolsDefaultOff = cs.ToolsDefaultOff
	opts.CompactNudgeTokens = cs.CompactNudgeTokens
	opts.IdleCompactionMinutes = cs.IdleCompactionMinutes
	opts.IdleCompactionPrompt = cs.IdleCompactionPrompt
	opts.CacheKeepWarmMinutes = cs.CacheKeepWarmMinutes
	opts.SystemPrompt = cs.SystemPrompt
	opts.DisableNotifications = cs.DisableNotifications
}

// validate reports what's wrong with st, or "". modelList is the catalog. An
// empty st.Model passes, and so does an unavailable one unless requireReady.
func (st Settings) validate(modelList []ModelInfo, requireReady bool) string {
	if st.Model != "" && requireReady && !isReadyModel(st.Model, modelList) {
		return unsupportedModelMessage(st.Model, modelList)
	}
	if msg := validateConversationOptions(db.ConversationOptions{
		ThinkingLevel:         st.ThinkingLevel,
		ToolOverrides:         st.ToolOverrides,
		CompactNudgeTokens:    st.CompactNudgeTokens,
		IdleCompactionMinutes: st.IdleCompactionMinutes,
		CacheKeepWarmMinutes:  st.CacheKeepWarmMinutes,
		SystemPrompt:          st.SystemPrompt,
	}); msg != "" {
		return msg
	}
	if st.IdleCompactionMinutes > 0 && !claudetool.IsToolEnabled(claudetool.CompactInPlaceName, st.ToolOverrides, false) {
		return "idle compaction needs the compact_in_place tool"
	}
	return validateModelReasoningLevel(findModelInfo(st.Model, modelList), st.ThinkingLevel)
}

// SettingsChange changes a conversation's settings: the body of POST
// /api/conversation/<id>/settings, and the settings in a new conversation's
// conversation_options. Absent fields keep their values. Profile, if present,
// first replaces all settings with the named profile's; the other fields then
// override those.
type SettingsChange struct {
	Profile               *string           `json:"profile"`
	Model                 *string           `json:"model"`
	ThinkingLevel         *string           `json:"thinking_level"`
	ToolOverrides         map[string]string `json:"tool_overrides"` // nil keeps; {} clears
	ToolsDefaultOff       *bool             `json:"tools_default_off"`
	CompactNudgeTokens    *int              `json:"compact_nudge_tokens"`
	IdleCompactionMinutes *int              `json:"idle_compaction_minutes"`
	IdleCompactionPrompt  *string           `json:"idle_compaction_prompt"`
	CacheKeepWarmMinutes  *int              `json:"cache_keep_warm_minutes"`
	SystemPrompt          *string           `json:"system_prompt"`
	DisableNotifications  *bool             `json:"disable_notifications"`
}

// overlay returns c with the fields present in o replacing its own.
func (c SettingsChange) overlay(o SettingsChange) SettingsChange {
	if o.Profile != nil {
		c.Profile = o.Profile
	}
	if o.Model != nil {
		c.Model = o.Model
	}
	if o.ThinkingLevel != nil {
		c.ThinkingLevel = o.ThinkingLevel
	}
	if o.ToolOverrides != nil {
		c.ToolOverrides = o.ToolOverrides
	}
	if o.ToolsDefaultOff != nil {
		c.ToolsDefaultOff = o.ToolsDefaultOff
	}
	if o.CompactNudgeTokens != nil {
		c.CompactNudgeTokens = o.CompactNudgeTokens
	}
	if o.IdleCompactionMinutes != nil {
		c.IdleCompactionMinutes = o.IdleCompactionMinutes
	}
	if o.IdleCompactionPrompt != nil {
		c.IdleCompactionPrompt = o.IdleCompactionPrompt
	}
	if o.CacheKeepWarmMinutes != nil {
		c.CacheKeepWarmMinutes = o.CacheKeepWarmMinutes
	}
	if o.SystemPrompt != nil {
		c.SystemPrompt = o.SystemPrompt
	}
	if o.DisableNotifications != nil {
		c.DisableNotifications = o.DisableNotifications
	}
	return c
}

// storedSettingsChange is the change a draft's stored options make: those
// set to other than their zero values.
func storedSettingsChange(model string, opts db.ConversationOptions) SettingsChange {
	var c SettingsChange
	if opts.Profile != "" {
		c.Profile = &opts.Profile
	}
	if model != "" {
		c.Model = &model
	}
	if opts.ThinkingLevel != "" {
		c.ThinkingLevel = &opts.ThinkingLevel
	}
	c.ToolOverrides = opts.ToolOverrides
	if opts.ToolsDefaultOff {
		c.ToolsDefaultOff = &opts.ToolsDefaultOff
	}
	if opts.CompactNudgeTokens != 0 {
		c.CompactNudgeTokens = &opts.CompactNudgeTokens
	}
	if opts.IdleCompactionMinutes != 0 {
		c.IdleCompactionMinutes = &opts.IdleCompactionMinutes
	}
	if opts.IdleCompactionPrompt != "" {
		c.IdleCompactionPrompt = &opts.IdleCompactionPrompt
	}
	if opts.CacheKeepWarmMinutes != 0 {
		c.CacheKeepWarmMinutes = &opts.CacheKeepWarmMinutes
	}
	if opts.SystemPrompt != "" {
		c.SystemPrompt = &opts.SystemPrompt
	}
	if opts.DisableNotifications {
		c.DisableNotifications = &opts.DisableNotifications
	}
	return c
}

// ChatOptions is conversation_options in a chat request. Its settings count
// where present (see SettingsChange), so that "" can override a profile's
// value; the model is the request's, not the options'.
type ChatOptions struct {
	db.ConversationOptions
	Change SettingsChange `json:"-"`
}

func (o *ChatOptions) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &o.ConversationOptions); err != nil {
		return err
	}
	if err := json.Unmarshal(b, &o.Change); err != nil {
		return err
	}
	o.Change.Model = nil
	return nil
}

// invalidSettings is an error the client can fix; its text says how.
type invalidSettings string

func (e invalidSettings) Error() string { return string(e) }

var errSettingsUnavailable = errors.New("this conversation's settings can't be changed")

// resolveSettings returns cur changed by change (see SettingsChange), checked.
// A model of "" means the server's default. A reasoning level carried over to
// a model that lacks it rounds to one the model has. Problems the client can
// fix are invalidSettings errors. The result is Edited if it differs from
// its profile's settings: cur's, or the change's profile's, filled in the
// same way.
func (s *Server) resolveSettings(ctx context.Context, cur ConversationSettings, change SettingsChange, modelList []ModelInfo) (ConversationSettings, error) {
	base := cur
	if change.Profile != nil {
		p, err := s.getProfile(ctx, *change.Profile)
		if errors.Is(err, sql.ErrNoRows) {
			return cur, invalidSettings(fmt.Sprintf("profile %q not found", *change.Profile))
		}
		if err != nil {
			return cur, err
		}
		base = ConversationSettings{Profile: p.Name, Settings: p.Settings}
	}
	if base.Model == "" {
		base.Model = s.effectiveDefaultModel(modelList)
	}
	base.Model = currentModelID(base.Model, modelList)
	base.ThinkingLevel, _ = roundModelReasoningLevel(findModelInfo(base.Model, modelList), base.ThinkingLevel)
	base.ToolOverrides = orEmpty(base.ToolOverrides)
	next := base
	if change.Model != nil {
		next.Model = *change.Model
	}
	if next.Model == "" {
		next.Model = s.effectiveDefaultModel(modelList)
	}
	next.Model = currentModelID(next.Model, modelList)
	if change.ThinkingLevel != nil {
		next.ThinkingLevel = *change.ThinkingLevel
	} else {
		next.ThinkingLevel, _ = roundModelReasoningLevel(findModelInfo(next.Model, modelList), next.ThinkingLevel)
	}
	if change.ToolOverrides != nil {
		next.ToolOverrides = orEmpty(change.ToolOverrides)
	}
	if change.ToolsDefaultOff != nil {
		next.ToolsDefaultOff = *change.ToolsDefaultOff
	}
	if change.CompactNudgeTokens != nil {
		next.CompactNudgeTokens = *change.CompactNudgeTokens
	}
	if change.IdleCompactionMinutes != nil {
		next.IdleCompactionMinutes = *change.IdleCompactionMinutes
	}
	if change.IdleCompactionPrompt != nil {
		next.IdleCompactionPrompt = *change.IdleCompactionPrompt
	}
	if change.CacheKeepWarmMinutes != nil {
		next.CacheKeepWarmMinutes = *change.CacheKeepWarmMinutes
	}
	if change.SystemPrompt != nil {
		next.SystemPrompt = *change.SystemPrompt
	}
	if change.DisableNotifications != nil {
		next.DisableNotifications = *change.DisableNotifications
	}
	// Switching a conversation's model needs a ready one, as /model does; a
	// new conversation's needs only to be constructible.
	msg := next.Settings.validate(modelList, cur.Model != "" && next.Model != cur.Model)
	if msg == "" {
		if _, err := s.llmManager.GetService(next.Model); err != nil {
			msg = unsupportedModelMessage(next.Model, modelList)
		}
	}
	if msg != "" {
		if change.Profile != nil && change.Model == nil {
			msg = fmt.Sprintf("profile %q: %s", next.Profile, msg)
		}
		return cur, invalidSettings(msg)
	}
	next.Edited = next.Profile != "" && (base.Edited || !next.equal(base.Settings))
	return next, nil
}

// newConversationSettings resolves the settings a new conversation starts
// with: change applied to the default profile, unless it names another.
// One naming the Assistant profile, as a new Assistant does, without the
// profile starts from the default one's settings, as its own, with the
// tools the Assistant answers with on and notifications off, unless change
// sets them.
func (s *Server) newConversationSettings(ctx context.Context, change SettingsChange, modelList []ModelInfo) (ConversationSettings, error) {
	var noProfile bool
	if change.Profile != nil && *change.Profile == db.AssistantProfile {
		_, err := s.getProfile(ctx, db.AssistantProfile)
		if noProfile = errors.Is(err, sql.ErrNoRows); noProfile {
			change.Profile = nil
		} else if err != nil {
			return ConversationSettings{}, err
		}
	}
	if change.Profile == nil {
		p, err := s.getDefaultProfile(ctx)
		if err != nil {
			return ConversationSettings{}, err
		}
		change.Profile = &p.Name
	}
	settings, err := s.resolveSettings(ctx, ConversationSettings{}, change, modelList)
	if err != nil || !noProfile {
		return settings, err
	}
	settings.Profile, settings.Edited = db.AssistantProfile, true
	if change.ToolOverrides == nil {
		settings.ToolOverrides = db.WithAssistantTools(settings.ToolOverrides)
	}
	if change.DisableNotifications == nil {
		settings.DisableNotifications = true
	}
	return settings, nil
}

// followProfile brings a conversation that hasn't edited its profile's
// settings up to the profile's current ones before its next turn starts. It
// does nothing while a turn runs, and keeps the settings if the profile was deleted or
// can't be used. It returns the service and model it followed to, or nil if
// it did nothing.
func (s *Server) followProfile(ctx context.Context, cm *ConversationManager) (llm.Service, string, error) {
	modelList := s.getModelList()
	var next ConversationSettings
	applied, err := cm.ApplySettings(ctx, modelList, func(cur ConversationSettings) (ConversationSettings, error) {
		if cur.Edited || cur.Profile == "" || cm.role != roleTopLevel || cm.IsAgentWorking() {
			return cur, nil
		}
		to, err := s.resolveSettings(ctx, cur, SettingsChange{Profile: &cur.Profile}, modelList)
		var invalid invalidSettings
		if errors.As(err, &invalid) {
			s.logger.Warn("Conversation keeps settings it can't take from its profile", "conversationID", cm.conversationID, "profile", cur.Profile, "error", err)
			return cur, nil
		}
		if err != nil {
			return cur, err
		}
		next = to
		return to, nil
	})
	switch {
	case errors.Is(err, errAgentWorking):
		// A turn started meanwhile; the next one follows.
		return nil, "", nil
	case err != nil || next.Model == "":
		return nil, "", err
	}
	// The model as applied, which may be spelled as stored.
	svc, err := s.llmManager.GetService(applied.Model)
	return svc, applied.Model, err
}

// changeSettings applies change to the conversation (see ApplySettings) and
// returns the settings now in effect.
func (s *Server) changeSettings(ctx context.Context, manager *ConversationManager, change SettingsChange) (ConversationSettings, error) {
	modelList := s.getModelList()
	settings, err := manager.ApplySettings(ctx, modelList, func(cur ConversationSettings) (ConversationSettings, error) {
		// Under ApplySettings' lock, which pinning the Assistant takes too.
		if err := s.checkProfileSwitch(ctx, manager.conversationID, cur.Profile, change); err != nil {
			return cur, err
		}
		return s.resolveSettings(ctx, cur, change, modelList)
	})
	// Messages queued behind an interrupted turn go out now.
	manager.drainQueueIfIdle()
	return settings, err
}

// handleGetConversationSettings handles GET /api/conversation/<id>/settings.
func (s *Server) handleGetConversationSettings(w http.ResponseWriter, r *http.Request, conversationID string) {
	conv, err := s.db.GetConversationByID(r.Context(), conversationID)
	if err != nil {
		http.Error(w, "Conversation not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, conversationSettings(*conv))
}

// handleConversationSettings handles POST /api/conversation/<id>/settings.
// It responds with the settings now in effect. A running turn is stopped
// first, as with /model, unless only the profile label or notifications
// change.
func (s *Server) handleConversationSettings(w http.ResponseWriter, r *http.Request, conversationID string) {
	if !s.checkConversationRequest(w, r, conversationID, "settings") {
		return
	}
	ctx := r.Context()
	var change SettingsChange
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&change); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	conv, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		http.Error(w, "Conversation not found", http.StatusNotFound)
		return
	}
	switch {
	case conv.Archived:
		http.Error(w, "conversation is archived", http.StatusConflict)
		return
	case conv.IsDraft:
		// A draft's settings travel with its first send.
		http.Error(w, "conversation is still a draft", http.StatusConflict)
		return
	}
	userEmail := r.Header.Get("X-ExeDev-Email")
	ctx = contextWithUserEmail(ctx, userEmail)
	manager, err := s.getOrCreateConversationManager(ctx, conversationID, userEmail)
	if err != nil {
		s.internalError(w, "Failed to get conversation manager", err, "conversationID", conversationID)
		return
	}
	settings, err := s.changeSettings(ctx, manager, change)
	var invalid invalidSettings
	switch {
	case errors.As(err, &invalid):
		http.Error(w, invalid.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, errSettingsUnavailable), errors.Is(err, errAgentWorking), errors.Is(err, db.ErrConflict):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		s.internalError(w, "Failed to apply settings", err, "conversationID", conversationID)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// ApplySettings changes the conversation's settings for subsequent turns:
// change gets the current ones and returns new ones, or an error to abort. It
// returns the settings in effect. Unless only the profile label, other than
// to or from the Assistant profile or one with pinned skills, or notifications change, it stops a running turn first, keeping queued messages for the caller to
// drain, and drops the loop so the next turn is built from the new settings. It renders a new system prompt if the
// template, the tools, or the profile's pinned skills changed (the latest system prompt is the one in
// effect; see compactedContext), and records a marker that says what changed.
// models name the models and their default reasoning in the marker.
func (cm *ConversationManager) ApplySettings(ctx context.Context, models []ModelInfo, change func(ConversationSettings) (ConversationSettings, error)) (ConversationSettings, error) {
	cm.modelSettingsMu.Lock()
	defer cm.modelSettingsMu.Unlock()

	conv, err := cm.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil {
		return ConversationSettings{}, err
	}
	opts := db.ParseConversationOptions(conv.ConversationOptions)
	from := conversationSettings(*conv)
	to, err := change(from)
	if err != nil {
		return from, err
	}
	// The model under another of its IDs is no change: it keeps the stored
	// one, which its loop runs under.
	if currentModelID(to.Model, models) == currentModelID(from.Model, models) {
		to.Model = from.Model
	}
	to.ToolOverrides = orEmpty(to.ToolOverrides)
	if to.Profile == from.Profile && to.Edited == from.Edited && to.equal(from.Settings) {
		return from, nil
	}
	switch {
	case to.SystemPrompt != from.SystemPrompt && cm.role != roleTopLevel:
		return from, fmt.Errorf("%w: only top-level conversations have custom system prompts", errSettingsUnavailable)
	case cm.role == roleBtwReader && (to.Profile != from.Profile || to.ToolsDefaultOff != from.ToolsDefaultOff || !maps.Equal(to.ToolOverrides, from.ToolOverrides) ||
		to.CompactNudgeTokens != from.CompactNudgeTokens || to.IdleCompactionMinutes != from.IdleCompactionMinutes ||
		to.IdleCompactionPrompt != from.IdleCompactionPrompt || to.CacheKeepWarmMinutes != from.CacheKeepWarmMinutes):
		// Its loop has a fixed toolset and prompt; see ensureLoop.
		return from, fmt.Errorf("%w: a /btw conversation can only change its model and reasoning", errSettingsUnavailable)
	}
	// From here on, a cancelled request mustn't leave the change half made.
	ctx = context.WithoutCancel(ctx)
	marker, regenerate, reload := settingsMarker(opts, from, to, models)
	reload = reload || to.ToolsDefaultOff != from.ToolsDefaultOff
	reload = reload || (cm.role == roleTopLevel && from.Profile != to.Profile)
	if marker != nil {
		marker.Previous = &from
	}
	// The Assistant profile's label brings the texting and Slack tools
	// (see chats).
	reload = reload || (from.Profile == db.AssistantProfile) != (to.Profile == db.AssistantProfile)
	// Skills pinned to a profile come and go with its label.
	if !regenerate && from.Profile != to.Profile && cm.profileSkillsDiffer(ctx, from.Profile, to.Profile) {
		regenerate, reload = true, true
	}
	// The manual Compact in Place button turns the tool on without nudges.
	// Configuring tools or the nudge yourself brings them back.
	keepNudgesOff := opts.DisableCompactNudges &&
		maps.Equal(to.ToolOverrides, from.ToolOverrides) && to.CompactNudgeTokens == from.CompactNudgeTokens
	reload = reload || opts.DisableCompactNudges != keepNudgesOff
	save := func() error {
		saved, _, err := cm.db.ModifyConversationOptions(ctx, cm.conversationID, func(o *db.ConversationOptions) bool {
			to.applyTo(o)
			o.DisableCompactNudges = keepNudgesOff
			return true
		})
		if err != nil {
			return err
		}
		cm.mu.Lock()
		cm.conversationOptions = saved
		cm.mu.Unlock()
		return nil
	}

	if !reload {
		// Only the label, notifications, or the spelling changed; the loop
		// has nothing to pick up.
		if err := save(); err != nil {
			return from, err
		}
		return to, cm.recordSettingsChange(ctx, nil, marker)
	}

	// Render first, so that a template that fails here changes nothing.
	var prompt renderedSystemPrompt
	if regenerate {
		next := opts
		to.applyTo(&next)
		if prompt, err = cm.renderSystemPrompt(ctx, next); err != nil {
			return from, invalidSettings("Invalid system_prompt: " + err.Error())
		}
	}

	// Stop a running turn the way the cancel button does, so it records its
	// end and clears agent_working, rather than with a bare loop reset. Unlike
	// the button, keep the queue: it goes out on the new settings, once the
	// caller drains it.
	cm.mu.Lock()
	cm.changingSettings = true
	cm.mu.Unlock()
	defer func() {
		cm.mu.Lock()
		cm.changingSettings = false
		cm.mu.Unlock()
	}()
	if cm.IsAgentWorking() {
		if err := cm.cancelConversation(ctx, false, ""); err != nil {
			return from, fmt.Errorf("failed to cancel active turn before settings change: %w", err)
		}
	}

	// Under the loop lifecycle lock, so no turn starts on the old settings,
	// or before the marker.
	var recordErr error
	err = cm.resetLoopAfter(true, func() error {
		if err := cm.checkProjectTurn(ctx); err != nil {
			return err
		}
		if cm.IsAgentWorking() {
			// A turn started after the cancel; don't kill it unannounced.
			return errAgentWorking
		}
		if err := save(); err != nil {
			return err
		}
		// The options are saved; from here on the loop must be reset
		// whatever fails.
		if recordErr = cm.db.ForceUpdateConversationModel(ctx, cm.conversationID, to.Model); recordErr != nil {
			return nil
		}
		var stored *generated.Message
		if regenerate {
			if stored, recordErr = cm.storeSystemPrompt(ctx, prompt); recordErr != nil {
				return nil
			}
		} else if cm.server != nil && cm.role == roleTopLevel && from.Profile != to.Profile {
			next := opts
			to.applyTo(&next)
			recordErr = cm.refreshProfilePromptExecutables(ctx, next)
			if recordErr != nil {
				return nil
			}
		}
		recordErr = cm.recordSettingsChange(ctx, stored, marker)
		return nil
	})
	if err != nil {
		return from, err
	}
	return to, recordErr
}

func (cm *ConversationManager) refreshProfilePromptExecutables(ctx context.Context, opts db.ConversationOptions) error {
	defs, err := cm.server.profileExecutableTools(ctx, opts.Profile)
	if err != nil {
		return err
	}
	tools, err := claudetool.NewExecutableTools(permittedExecutableTools(defs, opts), cm.HostDir)
	if err != nil {
		return err
	}
	rows, err := cm.db.ListMessagesForContext(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	return cm.refreshPromptExecutables(ctx, rows, tools)
}

// recordSettingsChange publishes a settings change: the new system prompt,
// if any, then the marker, if any; or else the conversation, whose options
// changed.
func (cm *ConversationManager) recordSettingsChange(ctx context.Context, prompt *generated.Message, marker *ModelChangeUserData) error {
	// Publish in sequence order: the prompt was stored before the marker.
	if prompt != nil {
		if err := cm.publishCreated(ctx, *prompt); err != nil {
			return err
		}
	}
	if marker != nil {
		return cm.recordModelChangeMarker(ctx, *marker)
	}
	conv, err := cm.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	cm.broadcastStream(StreamResponse{Conversation: conv})
	return nil
}

// settingsMarker describes the change from from to to, or returns nil if
// nothing the agent or user sees changes. reload reports whether the agent
// sees a change, so the loop has to be rebuilt: anything but the profile
// label or notifications changed. regenerate reports whether the system prompt has to be
// rendered again: its template or the tools listed with it changed. opts are
// the conversation's options before the change.
func settingsMarker(opts db.ConversationOptions, from, to ConversationSettings, models []ModelInfo) (marker *ModelChangeUserData, regenerate, reload bool) {
	m := ModelChangeUserData{}
	var parts []string
	if from.Profile != to.Profile {
		m.ProfileTo = to.Profile
		parts = append(parts, fmt.Sprintf("profile changed to %s", to.Profile))
	}
	// Nor does the agent see notifications.
	if from.DisableNotifications != to.DisableNotifications {
		if to.DisableNotifications {
			parts = append(parts, "notifications disabled")
		} else {
			parts = append(parts, "notifications enabled")
		}
	}
	labelParts := len(parts)
	if from.Model != to.Model {
		m.From, m.To = from.Model, to.Model
		m.FromDisplay, m.ToDisplay = modelDisplayName(from.Model, models), modelDisplayName(to.Model, models)
		parts = append(parts, fmt.Sprintf("model changed from %s to %s", m.FromDisplay, m.ToDisplay))
	}
	// The levels in effect: an unset one is its model's default, which only
	// some models name.
	reasoning := func(st ConversationSettings) string {
		if st.ThinkingLevel != "" {
			return st.ThinkingLevel
		}
		if info := findModelInfo(st.Model, models); info != nil && info.DefaultReasoningLevel != "" {
			return info.DefaultReasoningLevel
		}
		return "model's default"
	}
	if was, is := reasoning(from), reasoning(to); was != is {
		m.ReasoningFrom, m.ReasoningTo = was, is
		parts = append(parts, fmt.Sprintf("reasoning changed from %s to %s", m.ReasoningFrom, m.ReasoningTo))
	}
	for _, t := range claudetool.ToolRegistry {
		was := claudetool.IsToolEnabled(t.Name, from.ToolOverrides, opts.DisableAllTools || (from.ToolsDefaultOff && t.Name != claudetool.CompactInPlaceName))
		is := claudetool.IsToolEnabled(t.Name, to.ToolOverrides, opts.DisableAllTools || (to.ToolsDefaultOff && t.Name != claudetool.CompactInPlaceName))
		switch {
		case is && !was:
			m.ToolsOn = append(m.ToolsOn, t.Name)
		case was && !is:
			m.ToolsOff = append(m.ToolsOff, t.Name)
		}
	}
	if len(m.ToolsOn) > 0 {
		parts = append(parts, "tools turned on: "+strings.Join(m.ToolsOn, ", "))
	}
	if len(m.ToolsOff) > 0 {
		parts = append(parts, "tools turned off: "+strings.Join(m.ToolsOff, ", "))
	}
	compacting := claudetool.IsToolEnabled(claudetool.CompactInPlaceName, to.ToolOverrides, opts.DisableAllTools)
	if compacting && compactNudgeTokens(from.CompactNudgeTokens) != compactNudgeTokens(to.CompactNudgeTokens) {
		m.CompactNudgeTokens = compactNudgeTokens(to.CompactNudgeTokens)
		parts = append(parts, fmt.Sprintf("compaction nudge set to %dk tokens", m.CompactNudgeTokens/1000))
	}
	if from.IdleCompactionMinutes != to.IdleCompactionMinutes {
		if to.IdleCompactionMinutes == 0 {
			parts = append(parts, "idle compaction disabled")
		} else {
			parts = append(parts, fmt.Sprintf("idle compaction after %d minutes", to.IdleCompactionMinutes))
		}
	}
	if from.IdleCompactionPrompt != to.IdleCompactionPrompt {
		parts = append(parts, "idle compaction prompt changed")
	}
	if from.CacheKeepWarmMinutes != to.CacheKeepWarmMinutes {
		if to.CacheKeepWarmMinutes == 0 {
			parts = append(parts, "cache warming disabled")
		} else {
			parts = append(parts, fmt.Sprintf("cache kept warm for %d minutes", to.CacheKeepWarmMinutes))
		}
	}
	if from.SystemPrompt != to.SystemPrompt {
		m.SystemPromptChanged = true
		parts = append(parts, "system prompt changed")
	}
	if len(parts) == 0 {
		// Only the spelling changed, e.g. an explicit "off" for a tool that is
		// off by default.
		return nil, false, false
	}
	text := strings.Join(parts, "; ")
	m.Text = strings.ToUpper(text[:1]) + text[1:] + "."
	return &m, m.SystemPromptChanged || len(m.ToolsOn)+len(m.ToolsOff) > 0, len(parts) > labelParts
}

// profileSkillsDiffer reports whether the conversation would list different
// skills with profile a than with profile b.
func (cm *ConversationManager) profileSkillsDiffer(ctx context.Context, a, b string) bool {
	all := skills.ListAllWithIntegrations(cm.HostDir(), "", cm.integrationSkills.Skills(ctx))
	differ := func(integration bool) bool {
		listed := func(profile string) []skills.Skill {
			return skills.Filter(all, skills.Env{ExeDev: isExeDev(), ExeDevIntegration: integration, Profile: profile})
		}
		return !slices.EqualFunc(listed(a), listed(b), func(x, y skills.Skill) bool { return x.Name == y.Name })
	}
	env, integrations, err := cm.listIntegrations(ctx)
	if err != nil {
		// Whether an exe-dev integration is attached is unknown.
		cm.logger.Warn("failed to list integrations for skills", "error", err)
		return differ(false) || differ(true)
	}
	return differ(len(exeDevIntegrationsOf(env, integrations)) > 0)
}

func compactNudgeTokens(n int) int {
	if n == 0 {
		return defaultCompactNudgeTokens
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// decodeJSON decodes the request body into v. On failure it writes a 400
// and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}
