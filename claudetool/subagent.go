package claudetool

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"shelley.exe.dev/llm"
)

// SubagentRunner is the interface for running a subagent conversation.
// This is implemented by the server package to avoid import cycles.
type SubagentRunner interface {
	// RunSubagent sends prompt to the subagent conversation and returns an
	// acknowledgement immediately. The subagent reports back with
	// message_parent.
	// modelID is the requested model; empty keeps an existing subagent's
	// model, or gives a new subagent the parent's.
	// reasoning is the user-facing reasoning/thinking level for the subagent
	// (one of "off", "minimal", "low", "medium", "high", "xhigh", "max");
	// an empty string means "use the service/conversation default".
	RunSubagent(ctx context.Context, conversationID, prompt, modelID, reasoning string) (string, error)
	SubagentProfiles(context.Context, string) ([]SubagentProfile, error)
	PrepareSubagent(context.Context, string, string, string, string, bool, map[string]string) (string, string, string, string, bool, error)
}

type SubagentProfile struct {
	Name, Snippet, ModelID string
	ToolOverrides          map[string]string
	ToolsDefaultOff        bool
	ExecutableToolNames    []string
}

type subagentDispatchKey struct{}

// SetSubagentDispatch records the model and profile used at dispatch.
func SetSubagentDispatch(ctx context.Context, modelID, profile string) {
	if result, ok := ctx.Value(subagentDispatchKey{}).(*SubagentDisplayData); ok {
		result.Model = modelID
		result.Profile = profile
	}
}

// subagentReasoningLevels are the user-facing reasoning/thinking levels a
// subagent may be given via the "reasoning" parameter.
var subagentReasoningLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// isValidReasoningLevel reports whether s is a recognized reasoning level.
func isValidReasoningLevel(s string) bool {
	for _, l := range subagentReasoningLevels {
		if s == l {
			return true
		}
	}
	return false
}

// AvailableModel describes a model that subagent and llm_one_shot can use.
type AvailableModel struct {
	Name string // Value the agent passes as the "model" parameter
	ID   string // Model ID to run; may name a specific route (e.g. "gpt-6-sol@sub")
}

// resolveModel maps the agent-facing model name to the model ID to run.
func resolveModel(available []AvailableModel, name string) (string, error) {
	var names []string
	for _, m := range available {
		if m.Name == name {
			return m.ID, nil
		}
		names = append(names, m.Name)
	}
	return "", fmt.Errorf("unknown model %q; available: %s", name, strings.Join(names, ", "))
}

// SubagentTool provides the ability to spawn and interact with subagent conversations.
type SubagentTool struct {
	ParentConversationID string
	WorkingDir           *MutableWorkingDir
	Runner               SubagentRunner
	AvailableModels      []AvailableModel // Models the agent can choose from
	// ParentReasoning is the parent conversation's user-facing reasoning level
	// (one of "off", "minimal", "low", "medium", "high", "xhigh", "max",
	// or "" for the service default). Subagents inherit this when the "reasoning"
	// parameter is not specified.
	ParentReasoning string
	ToolsDefaultOff bool
	ToolOverrides   map[string]string
	// childToolNames are tools a child could register, before profile filtering.
	childToolNames []string
	llmProvider    LLMServiceProvider
	enableBrowser  bool
	hasVM          bool
	// DBPath is the Shelley database, named in the description's query
	// for listing subagents.
	DBPath    string
	slugLocks sync.Map // map[string]*sync.Mutex
}

func (s *SubagentTool) lockSlug(slug string) func() {
	lockValue, _ := s.slugLocks.LoadOrStore(slug, &sync.Mutex{})
	lock := lockValue.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

const subagentName = "subagent"

// subagentListQuery lists the conversation's delegated subagents with their
// working state and latest reply. Workers and /btw readers have a kind; a
// distilled conversation's source is a user-initiated child.
const subagentListQuery = `SELECT slug, agent_working, (SELECT json_extract(c.value, '$.Text') FROM messages m, json_each(m.llm_data, '$.Content') c WHERE m.conversation_id = s.conversation_id AND m.type = 'agent' AND json_extract(c.value, '$.Type') = 2 ORDER BY m.sequence_id DESC, c.key DESC LIMIT 1) AS last_reply FROM conversations s WHERE parent_conversation_id = '$SHELLEY_CONVERSATION_ID' AND NOT user_initiated AND json_extract(conversation_options, '$.kind') IS NULL`

func (s *SubagentTool) description(ctx context.Context) string {
	desc := `Delegate tasks to independent conversations, including parallel or
output-heavy work whose details should not fill your context.

Use a new slug to start a subagent; reuse its slug to continue that conversation.
A busy subagent receives the message during its current turn.
A new subagent with a profile uses that profile's tools, which may include tools you lack.
A new subagent without a profile inherits your tool settings.
To continue a subagent with a profile, reuse its slug; it keeps its saved tools.

The tool returns immediately; the subagent works in the background and reports
back with messages. Its messages will wake you, so end your turn rather than
checking on subagents.

To list your subagents, whether each is working, and its latest reply:
sqlite3 -json "` + s.DBPath + `" "` + subagentListQuery + `"

Subagents do not inherit your conversation. When writing prompts for subagents,
convey intent, nuance, and operational details — not just prescriptive instructions.
Explain how the task serves the user's broader goals, the rationale and constraints,
and what success looks like. Distinguish hard requirements from suggested approaches.
Give subagents enough context and autonomy to make good decisions and adapt as they learn.

Keep short context inline; put substantial context in reusable files, splitting
out shared material. Have subagents read primary sources directly.`
	if s.Runner != nil {
		profiles, err := s.Runner.SubagentProfiles(ctx, s.ParentConversationID)
		if err == nil && len(profiles) > 0 {
			desc += "\n\nDelegate a self-contained task when a second perspective, a specialist’s instructions, or parallel work would help. Choose a profile whose instructions and tools fit the task.\n\nAvailable profiles (tools shown for the expected model; a model override can change them):"
			for _, p := range profiles {
				desc += "\n" + p.Name
				if p.Snippet != "" {
					desc += "\n  - Description: " + p.Snippet
				}
				var names []string
				for _, name := range s.profileToolNames(p.ModelID) {
					if IsToolEnabled(name, p.ToolOverrides, p.ToolsDefaultOff) {
						names = append(names, name)
					}
				}
				names = append(names, p.ExecutableToolNames...)
				desc += "\n  - Tools available: " + strings.Join(append(names, "message_parent"), ", ")
			}
		}
	}
	return desc
}

func (s *SubagentTool) profileToolNames(modelID string) []string {
	names := append([]string(nil), s.childToolNames...)
	var service llm.Service
	if s.llmProvider != nil {
		service, _ = s.llmProvider.GetService(modelID)
	}
	for i, name := range names {
		if registeredToolName(name) == PatchName {
			names[i] = patchToolName(llm.PatchProfile(service), s.hasVM)
		}
	}
	if s.enableBrowser {
		names = append(names, "browser")
		if s.llmProvider == nil || (service != nil && service.SupportsImages()) {
			names = append(names, "read_image")
		}
	}
	if service != nil {
		for _, tool := range serverSideTools(service) {
			names = append(names, tool.Name)
		}
	}
	return names
}

// subagentInputSchema builds the JSON schema, including model enum when models are available.
func (s *SubagentTool) subagentInputSchema() string {
	modelProp := ""
	if len(s.AvailableModels) > 0 {
		// Build the enum array
		var enumItems []string
		for _, m := range s.AvailableModels {
			enumItems = append(enumItems, fmt.Sprintf("%q", m.Name))
		}
		modelProp = fmt.Sprintf(`,
    "model": {
      "type": "string",
      "description": "Optional. LLM model for the subagent. Overrides the profile's model; otherwise an existing subagent keeps its model and a new one inherits the parent's. Set only when the user asks for a specific model.",
      "enum": [%s]
    }`, strings.Join(enumItems, ", "))
	}

	// reasoning is always available, regardless of the model catalog.
	var reasoningEnum []string
	for _, l := range subagentReasoningLevels {
		reasoningEnum = append(reasoningEnum, fmt.Sprintf("%q", l))
	}
	reasoningProp := fmt.Sprintf(`,
    "reasoning": {
      "type": "string",
      "description": "Reasoning/thinking effort level. Overrides the profile; otherwise a new subagent inherits the parent's level and a profiled subagent keeps its saved level.",
      "enum": [%s]
    }`, strings.Join(reasoningEnum, ", "))

	return fmt.Sprintf(`{
  "type": "object",
  "required": ["slug", "prompt"],
  "properties": {
    "slug": {
      "type": "string",
      "description": "A short identifier for this subagent (e.g., 'research-api', 'test-runner')"
    },
    "prompt": {
      "type": "string",
      "description": "The message to send to the subagent. If it is still working, it receives the message during its current turn without being interrupted."
    },
    "profile": {
      "type": "string",
      "description": "Optional profile for a new subagent. Choose a listed profile when its use case fits; omit when continuing an existing subagent."
    }%s%s
  }
}`, modelProp, reasoningProp)
}

type subagentInput struct {
	Slug      string `json:"slug"`
	Prompt    string `json:"prompt"`
	Model     string `json:"model,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
	Profile   string `json:"profile,omitempty"`
}

// Tool returns an llm.Tool for the subagent functionality.
func (s *SubagentTool) Tool() *llm.Tool {
	return &llm.Tool{
		Name:        subagentName,
		Description: s.description(context.Background()),
		InputSchema: llm.MustSchema(s.subagentInputSchema()),
		Run:         llm.RunJSON(s.run),
	}
}

func (s *SubagentTool) run(ctx context.Context, req subagentInput) llm.ToolOut {
	// Validate slug
	if req.Slug == "" {
		return llm.ErrorfToolOut("slug is required")
	}
	req.Slug = SanitizeSlug(req.Slug)
	if req.Slug == "" {
		return llm.ErrorfToolOut("slug must contain alphanumeric characters")
	}

	if req.Prompt == "" {
		return llm.ErrorfToolOut("prompt is required")
	}

	unlockSlug := s.lockSlug(req.Slug)
	defer unlockSlug()

	// An omitted model is resolved by the runner: an existing subagent keeps
	// its own model, and a new one inherits the parent's.
	var modelID string
	if req.Model != "" {
		var err error
		if modelID, err = resolveModel(s.AvailableModels, req.Model); err != nil {
			return llm.ErrorToolOut(err)
		}
	}

	// Determine reasoning level: explicit choice > parent's reasoning level.
	reasoning := s.ParentReasoning
	if req.Reasoning != "" {
		if !isValidReasoningLevel(req.Reasoning) {
			return llm.ErrorfToolOut("unknown reasoning level %q; available: %s", req.Reasoning, strings.Join(subagentReasoningLevels, ", "))
		}
		reasoning = req.Reasoning
	}

	conversationID, actualSlug, profileModel, profileReasoning, profileApplied, err := s.Runner.PrepareSubagent(ctx, req.Slug, s.ParentConversationID, s.WorkingDir.Get(), req.Profile, s.ToolsDefaultOff, s.ToolOverrides)
	if err != nil {
		return llm.ErrorToolOut(err)
	}

	if modelID == "" && profileModel != "" {
		modelID = profileModel
	}
	if req.Reasoning == "" && profileApplied {
		reasoning = profileReasoning
	}

	display := SubagentDisplayData{Slug: actualSlug, ConversationID: conversationID}
	ack, err := s.Runner.RunSubagent(context.WithValue(ctx, subagentDispatchKey{}, &display), conversationID, req.Prompt, modelID, reasoning)
	if err != nil {
		return llm.ErrorfToolOut("subagent error: %w", err)
	}

	// Include actual slug in response if it differs from requested
	slugNote := ""
	if actualSlug != req.Slug {
		slugNote = fmt.Sprintf(" (Note: slug was changed to '%s' for uniqueness. Use '%s' for future messages to this subagent.)", actualSlug, actualSlug)
	}

	return llm.ToolOut{
		LLMContent: llm.TextContent(fmt.Sprintf("Subagent '%s':%s %s", actualSlug, slugNote, ack)),
		Display:    display,
	}
}

// SubagentDisplayData is the display data sent to the UI for subagent tool results.
type SubagentDisplayData struct {
	Slug           string `json:"slug"`
	ConversationID string `json:"conversation_id"`
	Model          string `json:"model,omitempty"`
	Profile        string `json:"profile"`
}

// SanitizeSlug makes slug a subagent slug: lowercase letters, digits and
// single hyphens. It is "" if nothing usable is left.
func SanitizeSlug(slug string) string {
	// Lowercase, keep alphanumeric and hyphens
	var result strings.Builder
	for _, r := range strings.ToLower(slug) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			result.WriteRune(r)
		} else if r == ' ' || r == '_' {
			result.WriteRune('-')
		}
	}
	// Remove consecutive hyphens and trim
	s := result.String()
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}
