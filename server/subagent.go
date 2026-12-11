package server

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/rivo/uniseg"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// SubagentRunner implements claudetool.SubagentRunner.
type SubagentRunner struct {
	server *Server
}

// NewSubagentRunner creates a new SubagentRunner.
func NewSubagentRunner(s *Server) *SubagentRunner {
	return &SubagentRunner{server: s}
}

func profileToolConfig(p Profile) claudetool.ToolSetConfig {
	var cfg claudetool.ToolSetConfig
	applyToolOptions(&cfg, db.ConversationOptions{
		ToolOverrides:   p.ToolOverrides,
		ToolsDefaultOff: p.ToolsDefaultOff,
	})
	return cfg
}

func (r *SubagentRunner) SubagentProfiles(ctx context.Context, parentID string) ([]claudetool.SubagentProfile, error) {
	var rows []generated.Profile
	var defs []claudetool.ExecutableTool
	if err := r.server.db.Queries(ctx, func(q *generated.Queries) (err error) {
		rows, err = q.ListProfiles(ctx)
		if err == nil {
			defs, err = readExecutableRegistry(ctx, q)
		}
		return err
	}); err != nil {
		return nil, err
	}
	var out []claudetool.SubagentProfile
	var inheritedModel string
	for _, row := range rows {
		p, err := profileFromRow(row)
		if err != nil {
			return nil, err
		}
		cfg := profileToolConfig(p)
		model := p.Model
		if model == "" {
			if inheritedModel == "" {
				inheritedModel, err = r.server.newSubagentModel(ctx, &parentID)
				if err != nil {
					return nil, err
				}
			}
			model = inheritedModel
		}
		profile := claudetool.SubagentProfile{Name: p.Name, Snippet: profileSnippet(p.SystemPrompt), ModelID: model, ToolOverrides: cfg.ToolOverrides, ToolsDefaultOff: cfg.DisableAllTools}
		for _, d := range availableExecutableGrants(defs, p.EnabledExecutableTools) {
			if claudetool.IsToolEnabled(d.Name, cfg.ToolOverrides, false) {
				profile.ExecutableToolNames = append(profile.ExecutableToolNames, d.Name)
			}
		}
		out = append(out, profile)
	}
	return out, nil
}

// profileSnippet is the first nonblank line of a profile's prompt, at most 160 graphemes.
func profileSnippet(prompt string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	if i := strings.IndexAny(line, "\r\u0085\u2028\u2029"); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)
	g := uniseg.NewGraphemes(line)
	for i := 1; g.Next(); i++ {
		if i == 160 {
			start, _ := g.Positions()
			if g.Next() {
				return line[:start] + "…"
			}
			break
		}
	}
	return line
}

// subagentRequestError is a subagent request that can't be met as asked, as
// opposed to a failure to carry one out.
type subagentRequestError struct{ error }

func (r *SubagentRunner) PrepareSubagent(ctx context.Context, slug, parentID, cwd, name string, toolsDefaultOff bool, overrides map[string]string) (string, string, string, string, bool, error) {
	s := r.server
	var profile Profile
	conv, created, err := s.db.PrepareSubagent(ctx, slug, parentID, cwd, func(q *generated.Queries, opts *db.ConversationOptions, created bool) error {
		if !created {
			if name != "" && name != opts.SubagentProfile {
				return subagentRequestError{errors.New("cannot change an existing subagent's profile")}
			}
			if opts.Kind == "" && opts.SubagentProfile == "" {
				var child claudetool.ToolSetConfig
				applyToolOptions(&child, *opts)
				saved := opts.SubagentParentToolPolicy
				if saved == nil {
					if tool := claudetool.SubagentToolPolicyConflict(child.ToolOverrides, child.DisableAllTools, overrides, toolsDefaultOff); tool != "" {
						return subagentRequestError{fmt.Errorf("subagent %q can use %s, which the parent does not allow; use a new slug", slug, tool)}
					}
				} else if claudetool.SubagentToolPolicyChanged(saved.Overrides, saved.DefaultOff, overrides, toolsDefaultOff, child) {
					return subagentRequestError{fmt.Errorf("parent tool settings changed since subagent %q was created; use a new slug", slug)}
				}
			}
			return nil
		}
		if name != "" {
			row, err := q.GetProfile(ctx, name)
			if errors.Is(err, sql.ErrNoRows) {
				return subagentRequestError{fmt.Errorf("no subagent profile %q", name)}
			}
			if err != nil {
				return fmt.Errorf("subagent profile %q: %w", name, err)
			}
			profile, err = profileFromRow(row)
			if err != nil {
				return err
			}
			if problem := profile.Settings.validate(s.getModelList(), profile.Model != ""); problem != "" {
				return subagentRequestError{fmt.Errorf("subagent profile %q: %s", name, problem)}
			}
			profileCfg := profileToolConfig(profile)
			opts.ToolOverrides = profileCfg.ToolOverrides
			opts.ToolsDefaultOff = profileCfg.DisableAllTools
			opts.SubagentProfile = name
			opts.SystemPrompt = profile.SystemPrompt
			opts.ThinkingLevel = profile.ThinkingLevel
		} else {
			opts.SubagentParentToolPolicy = &db.SubagentParentToolPolicy{DefaultOff: toolsDefaultOff, Overrides: overrides}
			opts.ToolOverrides = overrides
			opts.ToolsDefaultOff = toolsDefaultOff
		}
		return nil
	})
	if err != nil {
		return "", "", "", "", false, err
	}
	if !created {
		opts := db.ParseConversationOptions(conv.ConversationOptions)
		return conv.ConversationID, *conv.Slug, "", opts.ThinkingLevel, opts.SubagentProfile != "", nil
	}
	return conv.ConversationID, *conv.Slug, profile.Model, profile.ThinkingLevel, name != "" && profile.ThinkingLevel != "", nil
}

// RunSubagent implements claudetool.SubagentRunner.
func (r *SubagentRunner) RunSubagent(ctx context.Context, conversationID, prompt, modelID, reasoning string) (string, error) {
	return r.server.runSubagent(ctx, conversationID, prompt, modelID, reasoning, "")
}

// runSubagent sends prompt to subagent conversationID as its parent's. via
// names the program that sent it on the parent's behalf; "" is the parent's
// own subagent tool.
func (s *Server) runSubagent(ctx context.Context, conversationID, prompt, modelID, reasoning, via string) (string, error) {
	conv, convErr := s.db.GetConversationByID(ctx, conversationID)
	if convErr == nil {
		if _, ok := db.ManagedBtwReaderIdentity(*conv); ok {
			return "", fmt.Errorf("BTW reader %s cannot be used as delegated subagent work", conversationID)
		}
	}

	// Without a requested model, an existing subagent keeps its own model
	// and a new one inherits the parent's, then the server default
	// (preferring a ready model from the catalog; see effectiveDefaultModel).
	if modelID == "" {
		var err error
		modelID, err = s.inheritedSubagentModel(ctx, conversationID)
		if err != nil {
			return "", err
		}
	}

	// Run new-conversation hook for newly created subagent conversations.
	// We detect "new" by checking if the manager already exists.
	s.mu.Lock()
	_, alreadyActive := s.activeConversations[conversationID]
	s.mu.Unlock()
	if !alreadyActive {
		if convErr != nil {
			s.logger.Error("Failed to get conversation for new-conversation hook", "error", convErr, "conversationID", conversationID)
		} else if isManagedChild(*conv) {
			hookResult, hookErr := RunNewConversationHookIn(s.hooksDir, NewConversationHookInput{
				Prompt: prompt,
				Model:  modelID,
				Cwd:    derefString(conv.Cwd),
				Readonly: NewConversationReadonly{
					ConversationID: conversationID,
					IsSubagent:     true,
					ParentID:       *conv.ParentConversationID,
				},
			})
			if hookErr != nil {
				return "", fmt.Errorf("new-conversation hook: %w", hookErr)
			}
			if hookResult.Cwd != derefString(conv.Cwd) {
				if err := s.db.UpdateConversationCwd(ctx, conversationID, hookResult.Cwd); err != nil {
					s.logger.Error("Failed to update subagent cwd from hook", "error", err)
				}
			}
			if hookResult.Prompt != prompt {
				prompt = hookResult.Prompt
			}
			if hookResult.Model != modelID {
				if _, svcErr := s.llmManager.GetService(hookResult.Model); svcErr != nil {
					s.logger.Error("Hook returned unsupported model, keeping original", "hookModel", hookResult.Model, "error", svcErr)
				} else {
					modelID = hookResult.Model
				}
			}
		}
	}

	manager, err := s.getOrCreateConversationManager(ctx, conversationID, "")
	if err != nil {
		return "", fmt.Errorf("failed to get conversation manager: %w", err)
	}

	// Apply the requested reasoning level (inherited from the parent when the
	// caller didn't specify one). Must happen before AcceptUserMessage, which
	// builds the loop from the conversation's stored options. Empty reasoning
	// is a no-op, leaving the subagent's existing/default level intact.
	//
	// Fail loudly rather than run the subagent at the wrong reasoning level
	// while reporting success: the level is part of what the caller asked for.
	if err := manager.SetThinkingLevel(ctx, reasoning); err != nil {
		return "", fmt.Errorf("failed to set subagent reasoning level %q: %w", reasoning, err)
	}

	// Persist model on the subagent conversation record
	// UpdateConversationModel only sets the model if it's NULL, so this is safe for re-sends
	if modelID != "" {
		if err := s.db.UpdateConversationModel(ctx, conversationID, modelID); err != nil {
			s.logger.Warn("Failed to persist model on subagent conversation", "error", err, "conversationID", conversationID)
		}
	}

	// Get LLM service
	llmService, err := s.llmManager.GetService(modelID)
	if err != nil {
		return "", fmt.Errorf("failed to get LLM service: %w", err)
	}

	// Create user message
	userMessage := llm.Message{
		Role:    llm.MessageRoleUser,
		Content: []llm.Content{{Type: llm.ContentTypeText, Text: prompt}},
	}
	if convErr == nil && isDelegatedSubagent(*conv) {
		// New delegated work after Stop can report back to its parent again.
		s.resumeParentCompletions(*conv.ParentConversationID)
		// Mark the prompt as the parent's, so it is told apart from what the
		// user types into the subagent: the model sees it in <parent_message>,
		// the UI shows where it came from, and owesReport counts it.
		parentSlug := ""
		if parent, err := s.db.GetConversationByID(ctx, *conv.ParentConversationID); err == nil {
			parentSlug = derefString(parent.Slug)
		}
		ctx = contextWithTurnUserData(ctx, senderMessageUserData{
			SenderConversationID: *conv.ParentConversationID,
			SenderSlug:           parentSlug,
			SenderRelationship:   senderRelationshipParent,
			Via:                  via,
			Text:                 prompt,
		})
	}

	// A busy subagent receives the message at its current turn's next LLM
	// round, without interrupting the turn (see AcceptUserMessage).
	if _, err := manager.AcceptUserMessage(ctx, llmService, modelID, userMessage); err != nil {
		return "", fmt.Errorf("failed to accept user message: %w", err)
	}
	profile := ""
	if convErr == nil {
		profile = db.ParseConversationOptions(conv.ConversationOptions).SubagentProfile
	}
	claudetool.SetSubagentDispatch(ctx, modelID, profile)
	return "message sent; a busy subagent takes it right after its current tool call. It works in the background and reports back with message_parent.", nil
}

// inheritedSubagentModel returns the model of the subagent conversation, else
// of its parent, else the server default.
func (s *Server) inheritedSubagentModel(ctx context.Context, conversationID string) (string, error) {
	conv, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		return "", err
	}
	if conv.Model != nil && *conv.Model != "" {
		return *conv.Model, nil
	}
	return s.newSubagentModel(ctx, conv.ParentConversationID)
}

func (s *Server) newSubagentModel(ctx context.Context, parentID *string) (string, error) {
	if parentID != nil {
		parent, err := s.db.GetConversationByID(ctx, *parentID)
		if err != nil {
			return "", err
		}
		if parent.Model != nil && *parent.Model != "" {
			return *parent.Model, nil
		}
	}
	return s.effectiveDefaultModel(s.getModelList()), nil
}

// MessageParent implements claudetool.ParentMessenger.
func (r *SubagentRunner) MessageParent(ctx context.Context, conversationID, text string) error {
	conv, err := r.server.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		return fmt.Errorf("load conversation: %w", err)
	}
	return r.server.messageParent(ctx, *conv, text)
}

// isDelegatedSubagent reports whether conv is a subagent created by the
// subagent tool, as opposed to a /btw reader or an internal worker
// (transcription).
func isDelegatedSubagent(conv generated.Conversation) bool {
	return conversationRoleOf(conv) == roleSubagent
}

// messageParent queues text in the parent of the delegated subagent conv. It
// is stored as a user row whose user_data names the subagent, so the parent
// model sees it wrapped in <subagent_message> and the UI attributes it. A busy
// parent takes it at its next LLM request; an idle parent starts a turn.
func (s *Server) messageParent(ctx context.Context, conv generated.Conversation, text string) error {
	if !isDelegatedSubagent(conv) {
		return fmt.Errorf("conversation %s is not a subagent", conv.ConversationID)
	}
	s.mu.Lock()
	stopped := s.stoppedParents[*conv.ParentConversationID]
	s.mu.Unlock()
	if stopped {
		return fmt.Errorf("parent conversation %s was stopped", *conv.ParentConversationID)
	}
	parent, err := s.getOrCreateConversationManager(ctx, *conv.ParentConversationID, "")
	if err != nil {
		return fmt.Errorf("load parent conversation: %w", err)
	}
	parent.mu.Lock()
	modelID := parent.modelID
	parent.mu.Unlock()
	ctx = contextWithTurnUserData(ctx, senderMessageUserData{
		SenderConversationID: conv.ConversationID,
		SenderSlug:           derefString(conv.Slug),
		SenderRelationship:   senderRelationshipSubagent,
		Text:                 text,
	})
	return parent.InjectMessage(ctx, modelID, llm.UserStringMessage(text))
}

// queueSubagentErrorNotice queues, in the transaction that records its error
// row, a notice telling the parent of delegated subagent childID that its
// turn ended with errText before its final report. Nothing wakes an idle
// child, so the parent would otherwise wait on it indefinitely. Write
// transactions are serialized, so the notice either lands before a Stop,
// which clears it, or sees the Stop and is skipped. It returns the parent
// to wake once the transaction commits, or "".
func (s *Server) queueSubagentErrorNotice(ctx context.Context, q *generated.Queries, childID, errText string) (string, error) {
	child, err := q.GetConversation(ctx, childID)
	if err != nil {
		return "", err
	}
	if allowed, err := s.subagentWakeAllowed(ctx, q, child); err != nil || !allowed {
		return "", err
	}
	// A queued message starts the child's next turn, unless it waits behind
	// a transcription, which may yet fail.
	pending, err := db.ParseQueuedMessagesStrict(child.QueuedMessages)
	if err != nil {
		return "", err
	}
	if len(pending) > 0 && (pending[0].Kind != db.QueuedMessageKindTranscription || pending[0].State == db.QueuedMessageStateReady) {
		return "", nil
	}
	msgs, err := q.ListMessages(ctx, childID)
	if err != nil || !owesReport(msgs) {
		return "", err
	}
	parent, err := q.GetConversation(ctx, *child.ParentConversationID)
	if err != nil {
		return "", err
	}
	// Gateway error bodies can be long; the parent needs the gist.
	errText = truncateRunes(errText, 2000)
	text := fmt.Sprintf("Subagent %s stopped before its final report: its turn ended with an error. "+
		"To continue, send it a message with the subagent tool and the same slug.\n\n%s", subagentName(child), errText)
	data := interruptedSubagentUserData{ChildID: childID, Error: errText, Text: text}
	if err := queueSubagentNotice(ctx, q, parent, data); err != nil {
		return "", err
	}
	return parent.ConversationID, nil
}

// queueSubagentStartError tells parentID that its subagent childID, which
// via started for it with prompt, failed to start with startErr, and wakes
// the parent.
func (s *Server) queueSubagentStartError(ctx context.Context, parentID, childID, via, prompt string, startErr error) {
	ctx = context.WithoutCancel(ctx)
	noticed, err := s.db.QueriesTxRes(ctx, func(q *generated.Queries) (string, error) {
		child, err := q.GetConversation(ctx, childID)
		if err != nil {
			return "", err
		}
		if allowed, err := s.subagentWakeAllowed(ctx, q, child); err != nil || !allowed {
			return "", err
		}
		parent, err := q.GetConversation(ctx, parentID)
		if err != nil {
			return "", err
		}
		errText := truncateRunes(startErr.Error(), 2000)
		text := fmt.Sprintf("%s started subagent %s for you, but it failed to start: %s\n\n"+
			"To retry, send it its task with the subagent tool and the same slug. Its task:\n\n%s", via, subagentName(child), errText, truncateRunes(prompt, 8000))
		data := interruptedSubagentUserData{ChildID: childID, Error: errText, Text: text}
		return parent.ConversationID, queueSubagentNotice(ctx, q, parent, data)
	})
	switch {
	case err != nil:
		s.logger.Error("Failed to tell parent its subagent failed to start", "conversationID", childID, "error", err)
	case noticed != "":
		s.wakeParent(ctx, noticed)
	}
}

// wakeParent delivers a notice queued for parentID directly in the
// database: a running turn takes it at its next LLM request, and an idle
// parent starts a turn, unless it or an ancestor was stopped or archived
// since. The manager comes first: a Stop that this check misses finds it
// and clears the queue.
func (s *Server) wakeParent(ctx context.Context, parentID string) {
	ctx = context.WithoutCancel(ctx)
	cm, err := s.getOrCreateConversationManager(ctx, parentID, "")
	if err != nil {
		s.logger.Error("Failed to load parent for a subagent notice", "conversationID", parentID, "error", err)
		return
	}
	allowed, err := s.db.QueriesRes(ctx, func(q *generated.Queries) (bool, error) {
		parent, err := q.GetConversation(ctx, parentID)
		if err != nil {
			return false, err
		}
		return s.subagentWakeAllowed(ctx, q, parent)
	})
	if err != nil {
		s.logger.Error("Failed to check parent for a subagent notice", "conversationID", parentID, "error", err)
	}
	if !allowed {
		return
	}
	cm.refreshUserWaiting(ctx)
	cm.drainQueueIfIdle()
	s.notifySubscribers(ctx, parentID)
}

// subagentName names a subagent for its parent: "slug (id)".
func subagentName(child generated.Conversation) string {
	if slug := derefString(child.Slug); slug != "" {
		return slug + " (" + child.ConversationID + ")"
	}
	return child.ConversationID
}

var messageParentTool = (&claudetool.MessageParentTool{}).Tool()

const nudgeSubagentText = "You still owe your parent a final report. Continue the delegated task from where you left off, then send the outcome with message_parent(end_turn=true)."

func (s *Server) queueUnreportedTurnNudge(ctx context.Context, q *generated.Queries, id string) error {
	target, err := q.GetConversation(ctx, id)
	if err != nil || target.AgentWorking {
		return err
	}
	allowed, err := s.subagentWakeAllowed(ctx, q, target)
	if err != nil || !allowed {
		return err
	}
	pending, err := db.ParseQueuedMessagesStrict(target.QueuedMessages)
	if err != nil || len(pending) != 0 {
		return err
	}
	msgs, err := q.ListMessages(ctx, id)
	if err != nil || !owesReport(msgs) || alreadyWoken(msgs, false) {
		return err
	}
	return queueSubagentNotice(ctx, q, target, interruptedSubagentUserData{
		ChildID: id, Nudge: true, Text: nudgeSubagentText,
	})
}

// fromParent reports whether a user row is the parent's: a delegated prompt
// or a message the parent sent. A row without user_data is the user typing
// into the subagent directly. Prompts from before RunSubagent marked them
// read the same way.
func fromParent(msg generated.Message) bool {
	if msg.UserData == nil {
		return false
	}
	data, ok, _ := parseSenderMessageUserData([]byte(*msg.UserData))
	return ok && data.SenderRelationship == senderRelationshipParent
}

// owesReport reports whether the parent has sent something in msgs that no
// successful message_parent(end_turn=true) has answered yet. Messages the
// user types into the subagent are owed nothing.
func owesReport(msgs []generated.Message) bool {
	failed := make(map[string]bool) // tool_use IDs whose results are errors
	for i := len(msgs) - 1; i >= 0; i-- {
		msg, err := convertToLLMMessage(msgs[i])
		if err != nil {
			continue
		}
		switch msgs[i].Type {
		case string(db.MessageTypeAgent):
			for _, c := range msg.Content {
				if c.Type == llm.ContentTypeToolUse && c.ToolName == messageParentTool.Name && !failed[c.ID] && messageParentTool.EndsTurnWhen(c.ToolInput) {
					return false
				}
			}
		case string(db.MessageTypeUser):
			results := false
			for _, c := range msg.Content {
				if c.Type == llm.ContentTypeToolResult {
					results = true
					failed[c.ToolUseID] = c.ToolError
				}
			}
			if !results && fromParent(msgs[i]) {
				return true
			}
		}
	}
	return false
}

// Ensure SubagentRunner implements claudetool.SubagentRunner.
var (
	_ claudetool.SubagentRunner  = (*SubagentRunner)(nil)
	_ claudetool.ParentMessenger = (*SubagentRunner)(nil)
)

// cancelSubagentTree cancels the active turns of all subagent conversations
// beneath parentID (children, grandchildren, ...). When the user cancels a
// conversation they mean "stop all of this work", including work delegated to
// subagents — leaving those running would waste tokens on results nobody will
// consume (the parent's tool call awaiting them was just torn down).
//
// Only actively-working subagents are cancelled: an idle manager may still
// hold a hydrated loop, and CancelConversation would record a spurious
// "[Operation cancelled]" end-of-turn message on a turn that already
// finished.
func (s *Server) cancelSubagentTree(ctx context.Context, parentID string) {
	visited := map[string]bool{parentID: true}
	queue := []string{parentID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]

		children, err := s.db.GetSubagents(ctx, id)
		if err != nil {
			s.logger.Error("Failed to list subagents for cancellation", "conversationID", id, "error", err)
			continue
		}
		for _, child := range children {
			if !isManagedChild(child) {
				continue
			}
			if isBtwReader(child) {
				// A BTW is detached from parent-turn cancellation. Do not
				// cancel it or traverse through it.
				continue
			}
			if visited[child.ConversationID] {
				continue
			}
			visited[child.ConversationID] = true
			queue = append(queue, child.ConversationID)

			s.mu.Lock()
			mgr, active := s.activeConversations[child.ConversationID]
			s.mu.Unlock()
			if !active {
				continue
			}
			// A drain that passed the Stop fence may still be starting a turn.
			mgr.loopLifecycleMu.Lock()
			working := mgr.IsAgentWorking()
			mgr.loopLifecycleMu.Unlock()
			if !working {
				continue
			}
			if err := mgr.CancelConversation(ctx); err != nil {
				s.logger.Error("Failed to cancel subagent conversation", "conversationID", child.ConversationID, "parent", id, "error", err)
				continue
			}
			s.logger.Info("Cancelled subagent conversation", "conversationID", child.ConversationID, "parent", id)
		}
	}
}

// handleGetSubagents returns the list of subagents for a conversation.
func (s *Server) handleGetSubagents(w http.ResponseWriter, r *http.Request, conversationID string) {
	subagents, err := s.db.GetSubagents(r.Context(), conversationID)
	if err != nil {
		s.logger.Error("Failed to get subagents", "conversationID", conversationID, "error", err)
		http.Error(w, "Failed to get subagents", 500)
		return
	}

	writeJSON(w, http.StatusOK, subagents)
}

// StartSubagentRequest is the body of POST /api/conversation/{id}/subagent.
type StartSubagentRequest struct {
	Prompt string `json:"prompt"`
	// Slug names the subagent among the parent's: a new one starts a
	// subagent, an existing one continues it.
	Slug string `json:"slug"`
	// Source names the program starting the subagent, such as a timer, as
	// in ChatRequest. The subagent sees its prompt as the parent's, sent via
	// Source.
	Source string `json:"source"`
	// Model (an ID), Profile and Cwd are for a new subagent and default as
	// for the parent's subagent tool: the parent's model, no profile, and the
	// parent's directory. A continued subagent keeps its own.
	Model   string `json:"model,omitempty"`
	Profile string `json:"profile,omitempty"`
	Cwd     string `json:"cwd,omitempty"`
}

// handleStartSubagent handles POST /api/conversation/{id}/subagent: a program
// delegates a task to a subagent of conversation id, as the parent's subagent
// tool would, without a turn in the parent. The parent hears from the
// subagent as from its own: what it sends with message_parent, which wakes an
// idle parent, or Shelley's notice that its turn ended in an error first.
func (s *Server) handleStartSubagent(w http.ResponseWriter, r *http.Request, parentID string) {
	ctx := r.Context()
	var req StartSubagentRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "Invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	source, err := cleanAutomatedSource(req.Source)
	if err == nil && source == "" {
		err = errors.New("source is required: name the program starting the subagent")
	}
	slug := claudetool.SanitizeSlug(req.Slug)
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case req.Prompt == "":
		http.Error(w, "prompt is required", http.StatusBadRequest)
		return
	case slug == "":
		http.Error(w, "slug must contain letters or digits", http.StatusBadRequest)
		return
	}
	if !s.checkConversationRequest(w, r, parentID, "subagent") {
		return
	}
	parent, err := s.db.GetConversationByID(ctx, parentID)
	if err != nil {
		http.Error(w, "Conversation not found", http.StatusNotFound)
		return
	}
	switch {
	case parent.Archived:
		http.Error(w, "conversation is archived", http.StatusConflict)
		return
	case parent.IsDraft:
		http.Error(w, "conversation is still a draft", http.StatusConflict)
		return
	case conversationRoleOf(*parent) != roleTopLevel:
		http.Error(w, "only top-level conversations have subagents", http.StatusConflict)
		return
	}
	cwd := derefString(parent.Cwd)
	if req.Cwd != "" {
		var ok bool
		if cwd, ok = s.checkConversationDir(ctx, w, parentID, req.Cwd); !ok {
			return
		}
	}
	if req.Model != "" {
		if _, err := s.llmManager.GetService(req.Model); err != nil {
			http.Error(w, unsupportedModelMessage(req.Model, s.getModelList()), http.StatusBadRequest)
			return
		}
	}

	// The subagent gets what the parent's subagent tool would give it: the
	// parent's model, tool policy and reasoning, unless the request or a
	// profile says otherwise. The tool runs in a turn, which first takes
	// edits to the parent's profile (see followProfile). The parent is left
	// to take them at its next turn; the subagent gets them now.
	settings := conversationSettings(*parent)
	if !settings.Edited && settings.Profile != "" {
		to, err := s.resolveSettings(ctx, settings, SettingsChange{Profile: &settings.Profile}, s.getModelList())
		var invalid invalidSettings
		switch {
		case err == nil:
			settings = to
		case !errors.As(err, &invalid):
			s.internalError(w, "Failed to resolve settings", err, "conversationID", parentID)
			return
		}
	}
	// The report wakes the parent with its stored model if it can't take its
	// profile's edits.
	if _, err := s.llmManager.GetService(derefString(parent.Model)); parent.Model == nil || err != nil {
		http.Error(w, "conversation has no available model to take the subagent's report", http.StatusConflict)
		return
	}
	if !s.extractMessageSecrets(w, r, parentID, &req.Prompt, false) {
		return
	}
	opts := db.ParseConversationOptions(parent.ConversationOptions)
	settings.applyTo(&opts)
	var tools claudetool.ToolSetConfig
	applyToolOptions(&tools, opts)
	id, slug, profileModel, profileReasoning, profileApplied, err := NewSubagentRunner(s).PrepareSubagent(ctx, slug, parentID, cwd, req.Profile, tools.DisableAllTools, tools.ToolOverrides)
	var bad subagentRequestError
	if errors.As(err, &bad) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		s.internalError(w, "Failed to prepare subagent", err, "conversationID", parentID)
		return
	}
	child, err := s.db.GetConversationByID(ctx, id)
	if err != nil {
		s.internalError(w, "Failed to load subagent", err, "conversationID", id)
		return
	}
	// A new subagent takes the parent's model; a continued one keeps its own.
	model := cmp.Or(req.Model, profileModel)
	switch pinned := derefString(child.Model); {
	case pinned == "":
		model = cmp.Or(model, settings.Model)
	case model != "" && model != pinned:
		http.Error(w, fmt.Sprintf("subagent %s already uses model %s", slug, pinned), http.StatusBadRequest)
		return
	}
	reasoning := settings.ThinkingLevel
	if profileApplied {
		reasoning = profileReasoning
	}
	// New work after Stop can report back to the parent again; a Stop from
	// here on silences it.
	s.resumeParentCompletions(parentID)
	if _, err := s.runSubagent(ctx, id, req.Prompt, model, reasoning, source); err != nil {
		// A retry with the same slug gets the model this start was to have.
		if err := s.db.UpdateConversationModel(ctx, id, model); err != nil {
			s.logger.Error("Failed to pin model of subagent that failed to start", "conversationID", id, "error", err)
		}
		// The program may tell no one, so the parent hears, as it would of
		// an error that ends the subagent's turn.
		s.queueSubagentStartError(ctx, parentID, id, source, req.Prompt, err)
		if errors.Is(err, db.ErrConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
		} else {
			s.internalError(w, "Failed to start subagent", err, "conversationID", id)
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"conversation_id": id, "slug": slug})
}
