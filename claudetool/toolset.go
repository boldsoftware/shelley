// Package claudetool implements the tools Shelley exposes to models.
// Tool changes need matching UI widget updates (see AGENTS.md).
package claudetool

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"shelley.exe.dev/claudetool/browse"
	"shelley.exe.dev/gitstate"
	"shelley.exe.dev/llm"
)

// resolvePath resolves path against dir unless it is absolute, and cleans it.
func resolvePath(dir, path string) string {
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

// LLMServiceProvider is what tools need from the model layer.
type LLMServiceProvider interface {
	GetService(modelID string) (llm.Service, error)
	GetAvailableModels() []string
	GetWorkhorseService(conversationModelID string) (llm.Service, error)
}

// WorkingDir is a thread-safe mutable working directory.
type MutableWorkingDir struct {
	mu  sync.RWMutex
	dir string
}

// NewMutableWorkingDir creates a new MutableWorkingDir with the given initial directory.
func NewMutableWorkingDir(dir string) *MutableWorkingDir {
	return &MutableWorkingDir{dir: dir}
}

// Get returns the current working directory.
func (w *MutableWorkingDir) Get() string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.dir
}

// Set updates the working directory.
func (w *MutableWorkingDir) Set(dir string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dir = dir
}

// ToolSetConfig contains configuration for creating a ToolSet.
type ToolSetConfig struct {
	HTMLViewsEnabled func(context.Context) bool

	// WorkingDir is the initial working directory for tools.
	WorkingDir string
	// LLMProvider provides access to LLM services for tool validation.
	LLMProvider LLMServiceProvider
	// EnableJITInstall enables just-in-time tool installation.
	EnableJITInstall bool
	// BashResourceNotes appends notes to the output of local bash commands
	// on OOM kills, resource pressure, and nearly full disks.
	BashResourceNotes bool
	// EnableBrowser enables browser tools.
	EnableBrowser bool
	// ModelID is the model being used for this conversation.
	ModelID string

	// ReasoningLevel is the parent conversation's user-facing reasoning/thinking
	// level (one of "off", "minimal", "low", "medium", "high", "xhigh", or ""
	// for the service default). Subagents inherit this when their "reasoning"
	// parameter is not specified.
	ReasoningLevel string
	// OnWorkingDirChange is called when the working directory changes.
	// This can be used to persist the change to a database.
	OnWorkingDirChange func(newDir string)
	OnCheckoutEdit     func(context.Context, VM, string)
	// SubagentRunner is the runner for subagent conversations.
	// If set, the subagent tool will be available.
	SubagentRunner SubagentRunner
	// ParentMessenger, if set, provides the message_parent tool. The server
	// sets it only for delegated subagents.
	ParentMessenger ParentMessenger
	// InPlaceCompactor, if set, provides the compact_in_place tool (on
	// unless ToolOverrides turns it off).
	InPlaceCompactor InPlaceCompactor
	// UserMessageFinder, if set, provides the message_user tool (off unless
	// enabled by ToolOverrides). The server sets it only for top-level
	// conversations.
	UserMessageFinder UserMessageFinder

	// UserChat, if set, is the external chat message_user's messages also
	// go to.
	UserChat UserChat
	// Slack, if set, provides send_to_thread, send_to_channel and
	// add_reaction.
	Slack Slack
	// BackgroundJobs is told about bash commands moved to the background.
	BackgroundJobs            BackgroundJobs
	ChatSpecificGraphsEnabled func() bool
	// BashBackgroundAfter overrides DefaultBashBackgroundAfter when nonzero.
	BashBackgroundAfter time.Duration
	// UserWaiting, if set, reports whether a user message waits for the
	// running turn's next model request; see BashTool.UserWaiting.
	UserWaiting func() (bool, <-chan struct{})
	// BashUserWaitingBackgroundAfter overrides
	// DefaultBashUserWaitingBackgroundAfter when nonzero.
	BashUserWaitingBackgroundAfter time.Duration
	// DBPath is the Shelley database, named in the subagent tool's description.
	DBPath string
	// ParentConversationID is the ID of the parent conversation (for subagent tool).
	ParentConversationID string
	// ConversationID is the ID of the conversation these tools belong to.
	// This is exposed to bash commands via the SHELLEY_CONVERSATION_ID environment variable.
	ConversationID string
	// Env holds additional conversation context (slug, model, user email,
	// server port) exposed to bash/shell commands as SHELLEY_* environment
	// variables, matching the variables injected into interactive "!"
	// terminals. ConversationID above is authoritative for
	// SHELLEY_CONVERSATION_ID and overrides Env.ConversationID.
	Env ShelleyEnv
	// CommandEnv, if set, returns environment assignments for every bash
	// command, wherever it runs, read for each command so a change applies
	// at once: the conversation's commit identity (GIT_AUTHOR_* and
	// GIT_COMMITTER_*).
	CommandEnv func(context.Context) ([]string, error)
	// SubagentDepth is the nesting depth of this conversation.
	// 0 = top-level conversation, 1 = subagent, 2 = sub-subagent, etc.
	SubagentDepth int
	// MaxSubagentDepth is the maximum nesting depth for subagents.
	// Subagent tool is only available when SubagentDepth < MaxSubagentDepth.
	// A value of 0 means no limit (but SubagentRunner must still be set).
	// Set to 1 to allow only top-level conversations (depth 0) to spawn subagents.
	MaxSubagentDepth int
	// BuildAvailableModels, if set, is called by NewToolSet with the
	// conversation's model ID to compute the list of models that subagent /
	// llm_one_shot tools can choose from.
	// It is invoked each time a ToolSet is built so new conversations pick
	// up custom models added at runtime, instead of being stuck with a
	// snapshot taken at server start. If nil, the list is built from
	// LLMProvider.GetAvailableModels(), naming each model by its ID.
	BuildAvailableModels func(parentModelID string) []AvailableModel
	// ToolOverrides maps tool name to "on" or "off". Tools not listed use their default.
	ToolOverrides map[string]string
	// DisableAllTools disables every tool by default; ToolOverrides with "on" re-enable.
	DisableAllTools bool
	// VM, if set, is another machine the conversation works on: bash, patch
	// and change_dir calls then choose their target, it or this host (see
	// VM). WorkingDir is then on the VM, and HostDir is the one here.
	VM VM
	// HostDir, with a VM, is the conversation's working directory on this
	// host: its scratch space, where tools that only work here (read_image,
	// output_html, message_user, llm_one_shot) resolve relative paths.
	HostDir string
	// Secrets, if set, redacts stored secrets from every tool's output
	// (docs/secrets.md).
	Secrets Secrets
	// WebSearchEndpoint, if set, overrides service-discovered generic web search.
	WebSearchEndpoint string
	// WebSearchHTTPClient, if set, is used by WebSearchTool.
	WebSearchHTTPClient *http.Client
}

// ToolSet holds a set of tools for a single conversation.
// Each conversation should have its own ToolSet.
type ToolSet struct {
	tools      []*llm.Tool
	subagent   *SubagentTool
	cleanup    func()
	wd         *MutableWorkingDir
	hostWD     *MutableWorkingDir
	gitTracker *gitstate.Tracker
}

// Tools returns the tools in this set.
func (ts *ToolSet) Tools() []*llm.Tool {
	return ts.tools
}

// AddExecutableTools adds profile-owned tools after normal filtering.
func (ts *ToolSet) AddExecutableTools(defs []ExecutableTool, secrets Secrets) error {
	tools, err := NewExecutableTools(defs, ts.hostWD.Get)
	if err != nil {
		return err
	}
	names := make(map[string]bool, len(ts.tools))
	for _, tool := range ts.tools {
		names[tool.Name] = true
	}
	for _, tool := range tools {
		if names[tool.Name] {
			return fmt.Errorf("executable tool %q collides with an existing tool", tool.Name)
		}
	}
	if secrets != nil {
		tools = redactTools(tools, secrets)
	}
	ts.tools = append(ts.tools, tools...)
	return nil
}

// ToolsForTurn refreshes the delegation catalog without replacing tool handlers.
func (ts *ToolSet) ToolsForTurn(ctx context.Context) []*llm.Tool {
	if ts.subagent != nil {
		for i, tool := range ts.tools {
			if tool.Name == subagentName {
				tools := slices.Clone(ts.tools)
				refreshed := *tool
				refreshed.Description = ts.subagent.description(ctx)
				tools[i] = &refreshed
				return tools
			}
		}
	}
	return ts.tools
}

// Cleanup releases resources held by the tools (e.g., browser).
func (ts *ToolSet) Cleanup() {
	if ts.cleanup != nil {
		ts.cleanup()
	}
}

// WorkingDir returns the shared working directory.
func (ts *ToolSet) WorkingDir() *MutableWorkingDir {
	return ts.wd
}

// GitTracker returns the tracker for git state changes in the repositories
// the tools work in.
func (ts *ToolSet) GitTracker() *gitstate.Tracker {
	return ts.gitTracker
}

// ServerSideWebSearchCapable is implemented by services that support
// server-side web search. Only certain services/models qualify: the OpenAI
// Responses API (not legacy Chat Completions), and genuine Anthropic Claude
// models (not other models reached over the Anthropic Messages wire protocol).
type ServerSideWebSearchCapable interface {
	SupportsServerSideWebSearch() bool
}

// serverSideTools returns server-side tools appropriate for the given service.
// Server-side tools are executed on the LLM provider's infrastructure.
func serverSideTools(svc llm.Service) []*llm.Tool {
	// Every service that can run server-side web search advertises it via the
	// optional ServerSideWebSearchCapable interface. Bail out otherwise so we
	// never send a web_search tool a model can't handle (e.g. a third-party
	// model served over the Anthropic Messages or OpenAI Chat Completions wire
	// protocol by an LLM integration).
	if c, ok := svc.(ServerSideWebSearchCapable); !ok || !c.SupportsServerSideWebSearch() {
		return nil
	}
	switch svc.Provider() {
	case "anthropic":
		return []*llm.Tool{
			{
				Name:       "web_search",
				Type:       "web_search_20250305",
				ServerSide: true,
			},
		}
	case "openai":
		return []*llm.Tool{
			{
				Name:       "web_search",
				Type:       "web_search",
				ServerSide: true,
			},
		}
	case "gemini":
		return []*llm.Tool{
			{Name: "web_search", Type: "google_search", ServerSide: true},
		}
	}
	return nil
}

// NewToolSet creates a new set of tools for a conversation.
func NewToolSet(ctx context.Context, cfg ToolSetConfig) *ToolSet {
	workingDir := cfg.WorkingDir
	if workingDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			workingDir = home
		} else {
			workingDir = "/"
		}
	}
	wd := NewMutableWorkingDir(workingDir)
	hostWD := wd
	if cfg.VM != nil {
		hostWD = NewMutableWorkingDir(cfg.HostDir)
	}
	// The tracker reports this host's repositories.
	gitTracker := gitstate.NewTracker(hostWD.Get)

	env := cfg.Env
	env.ConversationID = cfg.ConversationID

	bashTool := &BashTool{
		WorkingDir:                 wd,
		GitTracker:                 gitTracker,
		LLMProvider:                cfg.LLMProvider,
		ModelID:                    cfg.ModelID,
		EnableJITInstall:           cfg.EnableJITInstall,
		Env:                        env,
		CommandEnv:                 cfg.CommandEnv,
		Jobs:                       cfg.BackgroundJobs,
		ChatSpecificGraphsEnabled:  cfg.ChatSpecificGraphsEnabled,
		BackgroundAfter:            cfg.BashBackgroundAfter,
		VM:                         cfg.VM,
		HostDir:                    hostWD,
		UserWaiting:                cfg.UserWaiting,
		UserWaitingBackgroundAfter: cfg.BashUserWaitingBackgroundAfter,
	}
	if cfg.BashResourceNotes {
		bashTool.resourceNotes = newResourceNotes()
	}

	patchProvider, patchProfile := "", "nested"
	if cfg.LLMProvider != nil && cfg.ModelID != "" {
		if svc, err := cfg.LLMProvider.GetService(cfg.ModelID); err == nil {
			patchProvider = svc.Provider()
			patchProfile = llm.PatchProfile(svc)
		}
	}
	patchTool := &PatchTool{OnCheckoutEdit: cfg.OnCheckoutEdit, WorkingDir: wd, Provider: patchProvider, Profile: patchProfile, VM: cfg.VM, HostDir: hostWD}

	changeDirTool := &ChangeDirTool{
		WorkingDir: wd,
		OnChange:   cfg.OnWorkingDirChange,
		VM:         cfg.VM,
		HostDir:    hostWD,
	}

	htmlBackendAllowed := cfg.VM == nil && IsToolEnabled("bash", cfg.ToolOverrides, cfg.DisableAllTools)
	var htmlViewsEnabled func(context.Context) bool
	if htmlBackendAllowed && cfg.HTMLViewsEnabled != nil {
		htmlViewsEnabled = cfg.HTMLViewsEnabled
	}
	tools := []*llm.Tool{
		bashTool.Tool(),
		patchTool.Tool(),
		changeDirTool.Tool(),
		(&OutputHTMLTool{WorkingDir: hostWD, ConversationID: cfg.ConversationID, Enabled: htmlViewsEnabled}).tool(ctx),
		(&OutputIframeTool{WorkingDir: hostWD}).Tool(),
	}

	if cfg.VM == nil {
		tools = append(tools, readCodeTool(wd))
	}

	// Build the available models list (shared by subagent and llm_one_shot tools).
	// Resolved fresh on each ToolSet construction so new conversations see
	// custom models added since server start.
	var availableModels []AvailableModel
	if cfg.BuildAvailableModels != nil {
		availableModels = cfg.BuildAvailableModels(cfg.ModelID)
	} else if cfg.LLMProvider != nil {
		for _, id := range cfg.LLMProvider.GetAvailableModels() {
			availableModels = append(availableModels, AvailableModel{Name: id, ID: id})
		}
	}

	// Add subagent tool if configured and depth limit not reached.
	// MaxSubagentDepth of 0 means no limit; otherwise, only add if depth < max.
	var subagentTool *SubagentTool
	canSpawnSubagents := cfg.SubagentRunner != nil && cfg.ParentConversationID != ""
	if canSpawnSubagents && (cfg.MaxSubagentDepth == 0 || cfg.SubagentDepth < cfg.MaxSubagentDepth) {
		subagentTool = &SubagentTool{
			ParentConversationID: cfg.ParentConversationID,
			WorkingDir:           wd,
			Runner:               cfg.SubagentRunner,
			AvailableModels:      availableModels,
			ParentReasoning:      cfg.ReasoningLevel,
			ToolsDefaultOff:      cfg.DisableAllTools,
			ToolOverrides:        cfg.ToolOverrides,
			DBPath:               cfg.DBPath,
			llmProvider:          cfg.LLMProvider,
			enableBrowser:        cfg.EnableBrowser,
			hasVM:                cfg.VM != nil,
		}
	}

	if cfg.InPlaceCompactor != nil {
		tools = append(tools, CompactInPlaceTool(cfg.InPlaceCompactor))
	}
	if cfg.UserMessageFinder != nil {
		tools = append(tools, MessageUserTool(cfg.UserMessageFinder, cfg.UserChat, hostWD))
	}

	if cfg.Slack != nil {
		tools = append(tools, SlackTools(cfg.Slack, wd)...)
	}

	// Add LLM one-shot tool if LLM provider is configured
	if cfg.LLMProvider != nil {
		llmOneShotTool := &LLMOneShotTool{
			LLMProvider:     cfg.LLMProvider,
			ModelID:         cfg.ModelID,
			WorkingDir:      hostWD,
			AvailableModels: availableModels,
		}
		tools = append(tools, llmOneShotTool.Tool())
	}

	var cleanup func()
	anyBrowserToolEnabled := false
	for _, name := range []string{"browser", "read_image"} {
		if IsToolEnabled(name, cfg.ToolOverrides, cfg.DisableAllTools) {
			anyBrowserToolEnabled = true
			break
		}
	}
	if cfg.EnableBrowser && anyBrowserToolEnabled {
		browserTools, browserCleanup := browse.RegisterBrowserTools(ctx)
		if len(browserTools) > 0 {
			// If the model doesn't support image inputs, drop read_image — it
			// returns image content the model cannot consume. The `browser`
			// tool's screenshot action also returns images, but it self-gates
			// at run time via llm.ServiceFromContext (see browse.screenshotRun),
			// so the combined browser tool stays available.
			modelSupportsImages := true
			if cfg.LLMProvider != nil && cfg.ModelID != "" {
				if svc, err := cfg.LLMProvider.GetService(cfg.ModelID); err == nil {
					modelSupportsImages = svc.SupportsImages()
				}
			}
			for _, bt := range browserTools {
				if bt.Name == "read_image" && !modelSupportsImages {
					continue
				}
				tools = append(tools, bt)
			}
		}
		cleanup = browserCleanup
	}

	// Add web search: prefer the model's native server-side web search tool
	// (Anthropic, OpenAI Responses, Gemini), and fall back to the generic
	// endpoint for models without built-in web search (e.g. DeepSeek,
	// Fireworks, xAI, custom providers).
	webSearchEndpoint := cfg.WebSearchEndpoint
	var modelSvc llm.Service
	if cfg.LLMProvider != nil && cfg.ModelID != "" {
		if svc, err := cfg.LLMProvider.GetService(cfg.ModelID); err == nil {
			modelSvc = svc
			if webSearchEndpoint == "" {
				if wsp, ok := svc.(WebSearchEndpointProvider); ok {
					webSearchEndpoint = wsp.WebSearchEndpoint()
				}
			}
		}
	}
	var nativeTools []*llm.Tool
	if modelSvc != nil {
		nativeTools = serverSideTools(modelSvc)
	}
	if len(nativeTools) > 0 {
		tools = append(tools, nativeTools...)
	} else if webSearchEndpoint != "" {
		tools = append(tools, (&WebSearchTool{
			Endpoint:   webSearchEndpoint,
			HTTPClient: cfg.WebSearchHTTPClient,
		}).Tool())
	}

	// The subagent description lists the tools a profile's child could get, so it comes last.
	if subagentTool != nil {
		for _, t := range tools {
			if !topLevelOnlyTool(t.Name) && t.Name != "browser" && t.Name != "read_image" && !t.ServerSide {
				subagentTool.childToolNames = append(subagentTool.childToolNames, t.Name)
			}
		}
		if cfg.MaxSubagentDepth == 0 || cfg.SubagentDepth+1 < cfg.MaxSubagentDepth {
			subagentTool.childToolNames = append(subagentTool.childToolNames, subagentName)
		}
		tools = append(tools, subagentTool.Tool())
	}

	tools = FilterTools(tools, cfg.ToolOverrides, cfg.DisableAllTools)
	if cfg.ParentMessenger != nil {
		messageParentTool := &MessageParentTool{Messenger: cfg.ParentMessenger, ConversationID: cfg.ConversationID}
		tools = append(tools, messageParentTool.Tool())
	}
	if cfg.Secrets != nil {
		tools = redactTools(tools, cfg.Secrets)
	}
	return &ToolSet{
		tools:      tools,
		subagent:   subagentTool,
		cleanup:    cleanup,
		wd:         wd,
		hostWD:     hostWD,
		gitTracker: gitTracker,
	}
}
