package server

import (
	"context"
	"encoding/json"
	"fmt"

	"shelley.exe.dev/db"
	"shelley.exe.dev/featureflags"
)

// FlagPerformanceHUD overlays a small heads-up display in the web UI showing
// live counters of hot reactive recomputations (message coalescing, render
// model rebuilds, markdown parses, scroll/resize handler fires, store
// notifications, ...). The counters themselves are always collected — they
// are plain Map increments, cheap enough to leave on — and are accessible
// from the browser console via window.__shelleyPerf regardless of the flag.
// The flag only controls whether the HUD overlay renders.
var FlagPerformanceHUD = featureflags.Register(featureflags.Flag{
	Name:        "performance-hud",
	Description: "Show a heads-up display of UI recomputation counters (also available via __shelleyPerf in the console).",
	Default:     false,
})

// FlagWorkspace turns on workspace mode: a pinned Assistant at / that routes
// work into projects, and the drawer grouped by project by default. Set at
// VM creation (POST /feature-flags {"name":"workspace","value":true}); the
// page and server read it on each load.
var FlagWorkspace = featureflags.Register(featureflags.Flag{
	Name:        db.WorkspaceFlag,
	Description: "Workspace mode: a pinned Assistant routes work into projects.",
	Default:     false,
})

var FlagHTMLViews = featureflags.Register(featureflags.Flag{
	Name:        "html-views",
	Description: "Pin HTML views beside chat, review selected context, and allow views to run saved shell commands on this host.",
	Default:     false,
})

func (s *Server) htmlViewsEnabled(ctx context.Context) bool {
	on, err := s.flagOn(ctx, FlagHTMLViews)
	if err != nil {
		s.logger.Error("Reading html-views flag", "error", err)
		return false
	}
	return on
}

// FlagNextPromptSuggestions asks the model, after each top-level turn, what
// the user will likely type next, and offers it in the empty composer.
var FlagNextPromptSuggestions = featureflags.Register(featureflags.Flag{
	Name:        "next-prompt-suggestions",
	Description: "After each turn, suggest the next message in the empty composer (Tab accepts). Costs one extra model request per turn, mostly prompt-cached where the model caches.",
	Default:     true,
})

// FlagDictationVocabulary asks the model, after each top-level turn that
// answers dictation, which terms the transcription got wrong, and adds them
// to the vocabulary that steers later transcriptions.
var FlagDictationVocabulary = featureflags.Register(featureflags.Flag{
	Name:        "dictation-vocabulary",
	Description: "After a turn that answers dictation, learn the names and terms the transcription got wrong, and send them to the transcription provider with this VM's later recordings. Joins the next-prompt suggestion request, or makes its own, mostly prompt-cached.",
	Default:     true,
})

// FlagAwaitingUser asks the model, after each top-level turn, whether the
// conversation is now waiting on the user, and records the answer in the
// message log: see db.TurnEnd.
var FlagAwaitingUser = featureflags.Register(featureflags.Flag{
	Name:        "awaiting-user",
	Description: "After each turn, ask the model whether the conversation is now waiting on you, as opposed to on work of its own such as a subagent. Joins the next-prompt suggestion request, or makes its own, mostly prompt-cached.",
	Default:     true,
})

// FlagProgressiveHistoryLoading gates paged conversation history loading in
// the web UI: load the most recent 100 messages first and fetch older pages
// on demand as the user scrolls up or navigates via TOC/search/permalinks.
var FlagProgressiveHistoryLoading = featureflags.Register(featureflags.Flag{
	Name:        "progressive-history-loading",
	Description: "Load the most recent 100 messages first in the web UI and fetch older pages when scrolling up. Reload the page to apply changes.",
	Default:     false,
})

// FlagAwaitingUserUI has the web UI show whose move each conversation is by
// what FlagAwaitingUser recorded (ui/src/utils/workingConversations.ts)
// instead of by whether work runs in it.
var FlagAwaitingUserUI = featureflags.Register(featureflags.Flag{
	Name:        "awaiting-user-ui",
	Description: "Show a conversation as yours to answer as soon as it waits on you, even while a job it started still runs, and mark one that expects to carry on by itself with an hourglass. Needs awaiting-user.",
	Default:     false,
})

// flagOn reports whether the boolean flag f is on: its stored override, or
// else its default.
func (s *Server) flagOn(ctx context.Context, f featureflags.Flag) (bool, error) {
	overrides, err := s.db.GetAllFeatureFlagOverrides(ctx)
	if err != nil {
		return false, err
	}
	raw, ok := overrides[f.Name]
	if !ok {
		return f.Default == true, nil
	}
	var on bool
	if err := json.Unmarshal([]byte(raw), &on); err != nil {
		return false, fmt.Errorf("feature flag %s: %w", f.Name, err)
	}
	return on, nil
}

// FlagDevProdTabs gives workspace mode's sidebar dev and prod tabs: prod
// lists the user's exe.dev VMs (see exe_vms.go).
var FlagDevProdTabs = featureflags.Register(featureflags.Flag{
	Name:        "dev-prod-tabs",
	Description: "Workspace mode: sidebar dev/prod tabs; prod lists your exe.dev VMs.",
	Default:     false,
})
