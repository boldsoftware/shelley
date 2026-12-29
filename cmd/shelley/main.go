package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/client"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/modelproviders"
	"shelley.exe.dev/models"
	"shelley.exe.dev/modelsources"
	"shelley.exe.dev/server"
	_ "shelley.exe.dev/server/notifications/channels" // register channel types
	"shelley.exe.dev/siwc"
	"shelley.exe.dev/skills"
	"shelley.exe.dev/templates"
	"shelley.exe.dev/version"
)

type GlobalConfig struct {
	DBPath                string
	DBPathSet             bool // -db was given explicitly
	Debug                 bool
	PredictableOnly       bool
	ConfigPath            string
	DefaultModel          string
	DisableLLMIntegration bool
	DisableGateway        bool
}

type shelleyConfig struct {
	LLMGateway   string `json:"llm_gateway"`
	DefaultModel string `json:"default_model"`
}

var discoverLLMIntegrations = modelsources.DiscoverLLMIntegrations

// registerGlobalFlags binds the process-wide global flags onto fs, writing into
// global. Extracted from main so tests can parse flags through a fresh FlagSet
// and assert defaults (notably that -default-model defaults to empty, which is
// what lets shelley.json's default_model take effect on VMs).
func registerGlobalFlags(fs *flag.FlagSet, global *GlobalConfig) {
	fs.StringVar(&global.DBPath, "db", "shelley.db", "Path to SQLite database file")
	fs.BoolVar(&global.Debug, "debug", false, "Enable debug logging")
	fs.BoolVar(&global.PredictableOnly, "predictable-only", false, "Use only the predictable service, ignoring all other models")
	fs.StringVar(&global.ConfigPath, "config", "", "Path to shelley.json configuration file (optional)")
	fs.StringVar(&global.DefaultModel, "default-model", "", "Default model for web UI (overrides shelley.json default_model; prefers the first ready tier-1 model when unset)")
	fs.BoolVar(&global.DisableLLMIntegration, "disable-llm-integration", false, "Ignore any discovered exe.dev llm integration")
	fs.BoolVar(&global.DisableGateway, "disable-gateway", false, "Ignore llm_gateway from shelley.json")
}

// flagWasSet reports whether name was given on the command line, as opposed
// to holding its default.
func flagWasSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func main() {
	// Define global flags
	var global GlobalConfig
	registerGlobalFlags(flag.CommandLine, &global)

	// Custom usage function
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [global-flags] <command> [command-flags]\n\n", os.Args[0])
		fmt.Fprintf(flag.CommandLine.Output(), "Global flags:\n")
		flag.PrintDefaults()
		fmt.Fprintf(flag.CommandLine.Output(), "\nCommands:\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  serve [flags]                 Start the web server\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  models [flags]                List the models the server would expose, without starting it\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  client [flags] <subcommand>   CLI client (chat, read, list, archive) (experimental)\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  mcp <command>                 Use MCP servers (list, call, add, rm, auth, restart)\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  partyline [command]           Start, join, post to and leave party lines\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  secret ID                     Write a secret from a message to a temporary file\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  skill <cat|ls|new> [name]     Read, list, or create skills\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  dtach <new|attach> ...        Legacy persistent PTY session helper\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  highlights <scaffold|verify|attach|show> ...  Commit file order and line highlights (git notes)\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  exe-scroll [args]              Run the embedded exe-scroll binary\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  unpack-template <name> <dir>  Unpack a project template to a directory\n")
		fmt.Fprintf(flag.CommandLine.Output(), "  version                       Print version information as JSON\n")
		fmt.Fprintf(flag.CommandLine.Output(), "\nUse '%s <command> -h' for command-specific help\n", os.Args[0])
	}

	// Parse all flags first
	flag.Parse()
	global.DBPathSet = flagWasSet(flag.CommandLine, "db")
	args := flag.Args()

	if len(args) == 0 {
		flag.Usage()
		os.Exit(1)
	}

	command := args[0]
	switch command {
	case "serve":
		runServe(global, args[1:])
	case "models":
		runModels(global, args[1:])
	case "client":
		client.Run(args[1:])
	case "mcp":
		client.RunMCP(args[1:])
	case "partyline":
		client.RunPartyline(args[1:])
	case "secret":
		client.RunSecret(args[1:])
	case "skill":
		runSkill(args[1:])
	case "dtach":
		runDtach(args[1:])
	case "highlights":
		runHighlights(args[1:])
	case "exe-scroll":
		runExeScroll(args[1:])
	case "unpack-template":
		runUnpackTemplate(args[1:])
	case "version":
		runVersion()
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", command)
		flag.Usage()
		os.Exit(1)
	}
}

func runSkill(args []string) {
	if len(args) == 0 {
		fmt.Fprintf(os.Stderr, "Usage: shelley skill <cat|ls|new> [name]\n")
		os.Exit(1)
	}

	wd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	switch args[0] {
	case "cat":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "Usage: shelley skill cat SKILL_NAME\n")
			os.Exit(1)
		}
		content, err := skills.FindByName(args[1], wd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Print(content)

	case "ls":
		all := skills.ListAll(wd, "")
		for _, s := range all {
			desc := s.Description
			if s.When != "" {
				desc = "[when: " + s.When + "] " + desc
			}
			if len(s.Profiles) > 0 {
				desc = "[profiles: " + strings.Join(s.Profiles, ", ") + "] " + desc
			}
			fmt.Printf("%s\t%s\n", s.Name, desc)
		}

	case "new":
		if len(args) < 2 {
			fmt.Fprintf(os.Stderr, "Usage: shelley skill new SKILL_NAME\n")
			os.Exit(1)
		}
		path, err := skills.CreateTemplate(args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(path)

	default:
		fmt.Fprintf(os.Stderr, "Unknown skill subcommand: %s\nUsage: shelley skill <cat|ls|new> [name]\n", args[0])
		os.Exit(1)
	}
}

func runServe(global GlobalConfig, args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.String("port", "9000", "Port to listen on")
	portFile := fs.String("port-file", "", "Write the actual listening port to this file (useful with --port 0)")
	systemdActivation := fs.Bool("systemd-activation", false, "Use systemd socket activation (listen on fd from systemd)")
	listenUnix := fs.String("listen-unix", "", "Serve the web UI on this Unix socket instead of a TCP port (-port is ignored)")
	requireHeader := fs.String("require-header", "", "Require this header on all API requests (e.g., X-Exedev-Userid)")
	socketPath := fs.String("socket", client.DefaultSocketPath(), "Path to Unix socket for local CLI client access (set to 'none' to disable)")
	banner := fs.String("banner", "", "If set, shows this text in a banner at the top of the UI (useful for marking demo instances)")
	userWaitingBackgroundAfter := fs.Duration("bash-user-waiting-background-after", claudetool.DefaultBashUserWaitingBackgroundAfter,
		"How long a bash command runs, with a user message waiting, before it moves to the background")
	fs.Parse(args)
	if *userWaitingBackgroundAfter <= 0 {
		fmt.Fprintln(os.Stderr, "-bash-user-waiting-background-after takes a positive duration")
		os.Exit(2)
	}

	logger := setupLogging(global.Debug)
	if err := server.ReapInheritedChildren(); err != nil {
		logger.Error("Failed to reap processes left by the previous binary", "error", err)
	}

	dbLock, err := lockServerDatabase(global.DBPath)
	if err != nil {
		logger.Error("Failed to acquire database ownership", "error", err)
		os.Exit(1)
	}
	defer dbLock.Close()

	database := setupDatabase(global.DBPath, logger)
	defer database.Close()

	// Set the database path for system prompt generation
	server.DBPath = global.DBPath

	// Build LLM configuration
	llmConfig, err := buildLLMConfig(global, logger, database)
	if err != nil {
		logger.Error("Failed to load config", "path", global.ConfigPath, "error", err)
		os.Exit(1)
	}

	// Initialize LLM service manager (includes custom model support via database)
	llmManager := server.NewLLMServiceManager(llmConfig)
	var providerManager *modelproviders.Manager
	var chatGPTPlans *siwc.Manager
	if !global.PredictableOnly {
		registry := llmManager.(*models.Manager)
		if err := registry.RefreshProviders(); err != nil {
			logger.Error("Failed to load saved providers", "error", err)
			os.Exit(1)
		}
		providerManager = modelproviders.New(database, registry, llmConfig.HTTPC)
		chatGPTPlans = setupChatGPTPlans(registry, database, logger)
	}

	// Log available models
	availableModels := llmManager.GetAvailableModels()
	logger.Info("Available models", "models", strings.Join(availableModels, ", "))

	toolSetConfig := setupToolSetConfig(llmManager, llmManager)
	// Predictable fixtures must not install packages for missing commands.
	if global.PredictableOnly {
		toolSetConfig.EnableJITInstall = claudetool.NoBashToolJITInstall
	}
	// Browser tests, which run predictable-only, check exact bash output
	// that a loaded test machine's notes would change.
	toolSetConfig.BashResourceNotes = !global.PredictableOnly
	toolSetConfig.BashUserWaitingBackgroundAfter = *userWaitingBackgroundAfter

	// Create server
	svr := server.NewServer(database, llmManager, toolSetConfig, logger, global.PredictableOnly, llmConfig.DefaultModel, *requireHeader)
	svr.SetModelRefresher(llmConfig.RefreshBuiltModels)
	svr.SetModelCatalogRefresher(llmConfig.RefreshModelCatalog, llmConfig.ModelDiscoveryIncomplete)
	svr.SetModelProviderManager(providerManager)
	if chatGPTPlans != nil {
		svr.SetChatGPTPlans(chatGPTPlans, llmManager.(*models.Manager).RefreshChatGPTPlans)
	}
	svr.Banner = *banner
	svr.SocketActivated = *systemdActivation

	// Load notification channels from DB.
	svr.ReloadNotificationChannels()

	// Resolve socket path: "none" disables the Unix socket listener
	effectiveSocket := *socketPath
	if effectiveSocket == "none" {
		effectiveSocket = ""
	}

	if *listenUnix != "" && *systemdActivation {
		logger.Error("-listen-unix and -systemd-activation are mutually exclusive")
		os.Exit(1)
	}

	if *listenUnix != "" {
		listener, listenerErr := server.ListenWebUnix(*listenUnix)
		if listenerErr != nil {
			logger.Error("Failed to create listener", "error", listenerErr)
			os.Exit(1)
		}
		err = svr.StartWithListeners(listener, effectiveSocket)
	} else if *systemdActivation {
		listeners, listenerErr := systemdListeners()
		if listenerErr != nil {
			logger.Error("Failed to get systemd listener", "error", listenerErr)
			os.Exit(1)
		}
		web, cli, extra, listenerErr := splitActivatedListeners(listeners, effectiveSocket)
		if listenerErr != nil {
			logger.Error("Failed to get systemd listener", "error", listenerErr)
			os.Exit(1)
		}
		for _, ln := range extra {
			logger.Warn("Ignoring socket-activated listener", "network", ln.Addr().Network(), "addr", ln.Addr().String())
			ln.Close() // systemd keeps its own descriptor
		}
		logger.Info("Using systemd socket activation", "cli_socket", cli != nil)
		svr.SocketListener = cli
		err = svr.StartWithListeners(web, effectiveSocket)
	} else {
		listener, listenerErr := net.Listen("tcp", ":"+*port)
		if listenerErr != nil {
			logger.Error("Failed to create listener", "error", listenerErr)
			os.Exit(1)
		}
		if *portFile != "" {
			actualPort := listener.Addr().(*net.TCPAddr).Port
			if writeErr := os.WriteFile(*portFile, []byte(fmt.Sprintf("%d\n", actualPort)), 0o644); writeErr != nil {
				logger.Error("Failed to write port file", "path", *portFile, "error", writeErr)
				os.Exit(1)
			}
		}
		err = svr.StartWithListeners(listener, effectiveSocket)
	}

	if err != nil {
		logger.Error("Server failed", "error", err)
		os.Exit(1)
	}
}

func setupLogging(debug bool) *slog.Logger {
	logLevel := slog.LevelInfo
	if debug {
		logLevel = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		Level: logLevel,
	}))
	slog.SetDefault(logger)
	return logger
}

func setupDatabase(dbPath string, logger *slog.Logger) *db.DB {
	database, err := db.New(db.Config{DSN: dbPath})
	if err != nil {
		logger.Error("Failed to initialize database", "error", err)
		os.Exit(1)
	}

	// Run database migrations
	if err := database.Migrate(context.Background()); err != nil {
		logger.Error("Failed to run database migrations", "error", err)
		os.Exit(1)
	}
	logger.Debug("Database migrations completed successfully")

	// Truncate the WAL at startup. The -wal file can grow large during
	// normal operation and a PASSIVE auto-checkpoint never shrinks it.
	if err := database.Checkpoint(context.Background()); err != nil {
		logger.Warn("Failed to checkpoint WAL at startup", "error", err)
	}

	// Note: stale agent_working values from a previous process are handled at
	// server start (Server.StartWithListeners -> db.ConsumeResumeAfterUpgrade),
	// which either clears them or resumes the interrupted turns after an upgrade
	// restart.
	return database
}

// runUnpackTemplate unpacks a project template to a directory
func runUnpackTemplate(args []string) {
	fs := flag.NewFlagSet("unpack-template", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: shelley unpack-template <template-name> <directory>\n\n")
		fmt.Fprintf(fs.Output(), "Unpacks a project template to the specified directory.\n\n")
		fmt.Fprintf(fs.Output(), "Available templates:\n")
		names, err := templates.List()
		if err != nil {
			fmt.Fprintf(fs.Output(), "  (error listing templates: %v)\n", err)
		} else if len(names) == 0 {
			fmt.Fprintf(fs.Output(), "  (no templates available)\n")
		} else {
			for _, name := range names {
				fmt.Fprintf(fs.Output(), "  %s\n", name)
			}
		}
	}
	fs.Parse(args)

	if fs.NArg() < 2 {
		fs.Usage()
		os.Exit(1)
	}

	templateName := fs.Arg(0)
	destDir := fs.Arg(1)

	// Verify template exists
	names, err := templates.List()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error listing templates: %v\n", err)
		os.Exit(1)
	}
	if !slices.Contains(names, templateName) {
		fmt.Fprintf(os.Stderr, "Error: template %q not found\n", templateName)
		fmt.Fprintf(os.Stderr, "Available templates: %s\n", strings.Join(names, ", "))
		os.Exit(1)
	}

	// Create destination directory if it doesn't exist
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating directory %q: %v\n", destDir, err)
		os.Exit(1)
	}

	// Unpack the template
	if err := templates.Unpack(templateName, destDir); err != nil {
		fmt.Fprintf(os.Stderr, "Error unpacking template: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("Template %q unpacked to %s\n", templateName, destDir)
}

// runVersion prints version information as JSON
func runVersion() {
	info := version.GetInfo()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(info); err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding version: %v\n", err)
		os.Exit(1)
	}
}

func modelRouteKeys(modelID string, info *models.ModelInfo) []string {
	if info == nil {
		return nil
	}
	provider := string(info.Provider)
	// Prefer the wire model identity: integration aliases can share a
	// catalog ID while actually sending different upstream model names.
	if info.APIModelName != "" {
		return []string{"api:" + provider + "/" + info.APIModelName}
	}
	baseID := modelID
	if info.Source != models.SourceCustomLabel {
		if candidate, _, qualified := strings.Cut(modelID, "@"); qualified && models.ByID(candidate) != nil {
			baseID = candidate
		}
	}
	keys := []string{"id:" + provider + "/" + baseID}
	if model := models.ByID(baseID); model != nil {
		keys = append(keys, "catalog:"+model.ID)
	}
	return keys
}

func isChatGPTSubscriptionRoute(info *models.ModelInfo, baseURL string) bool {
	return baseURL != "" && info != nil && info.Source != models.SourceCustomLabel &&
		info.Mode == "chatgpt" && info.BaseURL == baseURL
}

func setupToolSetConfig(llmProvider claudetool.LLMServiceProvider, llmManager server.LLMProvider) claudetool.ToolSetConfig {
	wd, err := os.Getwd()
	if err != nil {
		// Fallback to "/" if we can't get working directory
		wd = "/"
	}

	// Resolve the list of available models lazily, each time a ToolSet is
	// built. This lets newly-added custom models become visible to subagents
	// (and llm_one_shot) without restarting the server. See issue #195.
	buildAvailableModelsForIDs := func(availableIDs []string, preferredBaseURL, alwaysIncludeID string) []claudetool.AvailableModel {
		// Integration IDs may have an @integration suffix. Known models on
		// the preferred subscription go by their catalog ID: that is what
		// AssignTiers understands and what the agent sees in the tool enum,
		// while the full ID still routes the request through the subscription.
		names := make([]string, len(availableIDs))
		infos := make([]*models.ModelInfo, len(availableIDs))
		for i, id := range availableIDs {
			names[i] = id
			infos[i] = llmManager.GetModelInfo(id)
			if isChatGPTSubscriptionRoute(infos[i], preferredBaseURL) {
				if baseID, _, qualified := strings.Cut(id, "@"); qualified && models.ByID(baseID) != nil {
					names[i] = baseID
				}
			}
		}
		tiers := models.AssignTiers(names)
		var out []claudetool.AvailableModel
		nameCount := make(map[string]int)
		for i, id := range availableIDs {
			info := infos[i]
			// Only surface tier-1 models to agents; tier-2 models are
			// overshadowed by a better available sibling (see
			// models.AssignTiers) or are unknown integration models and would
			// just clutter the model enum. Explicit custom models stay visible.
			keepParentRoute := alwaysIncludeID != "" && id == alwaysIncludeID
			if !keepParentRoute && tiers[names[i]] == models.Tier2 && (info == nil || info.Source != models.SourceCustomLabel && info.SourceID == "") {
				continue
			}
			if info != nil && info.SourceID != "" {
				names[i] = info.APIModelName
			}
			nameCount[names[i]]++
			out = append(out, claudetool.AvailableModel{Name: names[i], ID: id})
		}
		// Names must identify exactly one route; fall back to the full ID
		// when two surviving routes would otherwise share a name.
		for i := range out {
			if nameCount[out[i].Name] > 1 {
				out[i].Name = out[i].ID
			}
		}
		return out
	}

	buildAvailableModels := func(parentModelID string) []claudetool.AvailableModel {
		availableIDs := llmManager.GetAvailableModels()
		parentInfo := llmManager.GetModelInfo(parentModelID)
		// Bound the helper tool enum, retaining the parent even when unlisted.
		if parentInfo != nil && parentInfo.SourceID != "" {
			scoped := []string{parentModelID}
			for _, id := range availableIDs {
				info := llmManager.GetModelInfo(id)
				if id != parentModelID && info != nil && info.SourceID == parentInfo.SourceID && len(scoped) < 32 {
					scoped = append(scoped, id)
				}
			}
			return buildAvailableModelsForIDs(scoped, "", parentModelID)
		}
		availableIDs = slices.DeleteFunc(slices.Clone(availableIDs), func(id string) bool {
			info := llmManager.GetModelInfo(id)
			return info != nil && info.SourceID != ""
		})
		if parentInfo == nil || !isChatGPTSubscriptionRoute(parentInfo, parentInfo.BaseURL) {
			alwaysInclude := ""
			if parentInfo != nil && parentInfo.Mode != "chatgpt" && parentInfo.BaseURL != "" {
				alwaysInclude = parentModelID
			}
			return buildAvailableModelsForIDs(availableIDs, "", alwaysInclude)
		}

		// Prefer the parent's ChatGPT subscription when it also serves a
		// model available through another route. Keep unrelated models from
		// other integrations selectable.
		infos := make(map[string]*models.ModelInfo, len(availableIDs))
		for _, id := range availableIDs {
			infos[id] = llmManager.GetModelInfo(id)
		}

		candidateIDs := append([]string(nil), availableIDs...)
		if !slices.Contains(candidateIDs, parentModelID) {
			candidateIDs = append(candidateIDs, parentModelID)
		}
		visibleSubscriptionKeys := make(map[string]struct{})
		for _, model := range buildAvailableModelsForIDs(candidateIDs, parentInfo.BaseURL, parentModelID) {
			info := infos[model.ID]
			if info == nil && model.ID == parentModelID {
				info = parentInfo
			}
			if !isChatGPTSubscriptionRoute(info, parentInfo.BaseURL) {
				continue
			}
			for _, key := range modelRouteKeys(model.ID, info) {
				visibleSubscriptionKeys[key] = struct{}{}
			}
		}

		preferredIDs := make([]string, 0, len(availableIDs)+1)
		foundParent := false
		for _, id := range availableIDs {
			info := infos[id]
			if !isChatGPTSubscriptionRoute(info, parentInfo.BaseURL) && (info == nil || info.Source != models.SourceCustomLabel) {
				duplicateOfSubscription := false
				for _, key := range modelRouteKeys(id, info) {
					if _, ok := visibleSubscriptionKeys[key]; ok {
						duplicateOfSubscription = true
						break
					}
				}
				if duplicateOfSubscription {
					continue
				}
			}
			preferredIDs = append(preferredIDs, id)
			foundParent = foundParent || id == parentModelID
		}
		if !foundParent {
			preferredIDs = append(preferredIDs, parentModelID)
		}
		return buildAvailableModelsForIDs(preferredIDs, parentInfo.BaseURL, parentModelID)
	}

	return claudetool.ToolSetConfig{
		WorkingDir:           wd,
		LLMProvider:          llmProvider,
		EnableJITInstall:     claudetool.EnableBashToolJITInstall,
		EnableBrowser:        true,
		BuildAvailableModels: buildAvailableModels,
	}
}

// buildLLMConfig composes the set of built-in models the server should
// expose. Sources are evaluated in order; the first to claim a model ID
// wins:
//
//  1. Each discovered exe.dev "llm" integration (llm first, then by name).
//     The primary one (llm, or with none attached, the first) serves bare
//     model IDs; the rest get an "@<name>" suffix, so IDs hold as other
//     integrations come and go.
//  2. The exe.dev gateway from shelley.json's llm_gateway, if set and no
//     exe.dev LLM integration was discovered via reflection. Any non-empty
//     provider env var overrides the gateway's implicit credential for
//     that provider (legacy behavior).
//  3. Provider env vars (ANTHROPIC_API_KEY, ...) when no gateway is set.
//  4. Predictable (always available).
//
// Custom DB-backed models load on top of the returned set.
func buildLLMConfig(global GlobalConfig, logger *slog.Logger, database *db.DB) (*server.LLMConfig, error) {
	config, err := loadConfig(global.ConfigPath)
	if err != nil {
		return nil, err
	}
	var mu sync.Mutex

	var previous []*modelsources.LLMIntegrationConfig
	var knownIntegration bool
	discover := func(ctx context.Context) modelsources.LLMIntegrationDiscoveryResult {
		if global.DisableLLMIntegration {
			return modelsources.LLMIntegrationDiscoveryResult{}
		}
		result := discoverLLMIntegrations(ctx, nil, logger)
		if ctx.Err() != nil {
			return result
		}
		if result.ReflectionFailed && knownIntegration {
			result.Found = true
			var retained []*modelsources.LLMIntegrationConfig
			for _, old := range previous {
				if slices.Contains(result.DeniedURLs, old.URL) {
					continue
				}
				replacement := old
				for _, current := range result.Integrations {
					if current.URL == old.URL {
						copy := *current
						copy.Primary = old.Primary
						replacement = &copy
						break
					}
				}
				retained = append(retained, replacement)
			}
			result.Integrations = retained
			previous = retained
		} else if !result.ReflectionFailed {
			for _, missing := range result.Unverified {
				for _, old := range previous {
					if old.URL == missing.URL && old.Primary == missing.Primary {
						copy := *old
						copy.Primary = missing.Primary
						result.Integrations = append(result.Integrations, &copy)
						break
					}
				}
			}
			slices.SortStableFunc(result.Integrations, func(a, b *modelsources.LLMIntegrationConfig) int {
				if a.Primary == b.Primary {
					return 0
				}
				if a.Primary {
					return -1
				}
				return 1
			})
		}
		if !result.ReflectionFailed {
			previous = result.Integrations
			knownIntegration = result.Found
		} else if !knownIntegration && len(result.Integrations) > 0 {
			previous = result.Integrations
			knownIntegration = true
		}
		return result
	}
	initial := discover(context.Background())
	defaultModel, sources := buildLLMModelSourcesFromDiscovery(global, config, logger, initial)

	httpc := llmhttp.NewClient(nil)
	refresh := func(ctx context.Context) ([]models.Built, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		oldPrevious := previous
		oldKnownIntegration := knownIntegration
		result := discover(ctx)
		if err := ctx.Err(); err != nil {
			previous = oldPrevious
			knownIntegration = oldKnownIntegration
			return nil, true, err
		}
		_, sources := buildLLMModelSourcesFromDiscovery(global, config, logger, result)
		return modelsources.Build(models.All(), sources, httpc, logger), result.Incomplete, nil
	}
	return &server.LLMConfig{
		Models:                   modelsources.Build(models.All(), sources, httpc, logger),
		TranscriptionModels:      modelsources.TranscriptionModels(sources),
		DefaultModel:             defaultModel,
		DB:                       database,
		HTTPC:                    httpc,
		ModelDiscoveryIncomplete: initial.Incomplete,
		RefreshModelCatalog:      refresh,
		RefreshBuiltModels: func(ctx context.Context) ([]models.Built, error) {
			built, _, err := refresh(ctx)
			return built, err
		},
		Logger: logger,
	}, nil
}

func loadConfig(path string) (shelleyConfig, error) {
	if path == "" {
		return shelleyConfig{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return shelleyConfig{}, nil
		}
		return shelleyConfig{}, fmt.Errorf("read config file: %w", err)
	}
	var config shelleyConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return shelleyConfig{}, fmt.Errorf("parse config file: %w", err)
	}
	return config, nil
}

func buildLLMModelSources(ctx context.Context, global GlobalConfig, config shelleyConfig, logger *slog.Logger) (string, []modelsources.Source) {
	var discovered modelsources.LLMIntegrationDiscoveryResult
	if !global.DisableLLMIntegration {
		discovered = discoverLLMIntegrations(ctx, nil, logger)
	}
	return buildLLMModelSourcesFromDiscovery(global, config, logger, discovered)
}

func buildLLMModelSourcesFromDiscovery(global GlobalConfig, config shelleyConfig, logger *slog.Logger, discovered modelsources.LLMIntegrationDiscoveryResult) (string, []modelsources.Source) {
	defaultModel := global.DefaultModel
	anthropicKey := os.Getenv("ANTHROPIC_API_KEY")
	openAIKey := os.Getenv("OPENAI_API_KEY")
	geminiKey := os.Getenv("GEMINI_API_KEY")
	fireworksKey := os.Getenv("FIREWORKS_API_KEY")
	// DEPRECATED: Per-provider env-var credentials are frozen. Do NOT add new
	// env vars or models here; new models belong to the exe.dev LLM gateway or
	// an exe.dev LLM integration. OPENAI_API_KEY also serves transcription.

	var sources []modelsources.Source

	// 1. exe.dev LLM integrations.
	var integs []*modelsources.LLMIntegrationConfig
	llmIntegrationFound := false
	llmIntegrationFound = discovered.Found
	integs = discovered.Integrations
	for _, integ := range integs {
		suffix := ""
		if !integ.Primary {
			suffix = "@" + integ.Name
		}
		src := modelsources.LLMIntegration(integ, suffix)
		if geminiKey != "" {
			// GEMINI_API_KEY predates Gemini on integrations; it keeps
			// serving Gemini rather than moving that spend to them.
			src = src.WithoutProvider(models.ProviderGemini)
		}
		sources = append(sources, src)
	}

	gateway := strings.TrimSuffix(config.LLMGateway, "/")
	if config.DefaultModel != "" && defaultModel == "" {
		defaultModel = config.DefaultModel
		logger.Info("Using default model from config", "model", config.DefaultModel)
	}

	if global.DisableGateway {
		gateway = ""
	}

	// 2. Gateway (Anthropic, OpenAI, Fireworks, xAI, Gemini). Per-provider env
	// vars override the gateway's implicit credential for those providers; xAI
	// is gateway-only (no direct env-var credential).
	if gateway != "" && llmIntegrationFound {
		logger.Info("Skipping LLM gateway because an exe.dev LLM integration was discovered")
		if geminiKey != "" {
			sources = append(sources, modelsources.Env("", "", geminiKey, ""))
		}
	} else if gateway != "" {
		logger.Info("Using LLM gateway", "gateway", gateway)
		sources = append(sources, modelsources.Gateway(gateway, anthropicKey, openAIKey, geminiKey, fireworksKey))
	} else if anthropicKey != "" || openAIKey != "" || geminiKey != "" || fireworksKey != "" {
		// 3. Env vars.
		sources = append(sources, modelsources.Env(anthropicKey, openAIKey, geminiKey, fireworksKey))
	}

	// 4. Predictable always available.
	sources = append(sources, modelsources.Predictable())
	return defaultModel, sources
}

func modelsCommandDefaultID(configured string, modelList []models.Built, predictableOnly bool) string {
	visible := func(model models.Built) bool {
		return (model.ID == "predictable") == predictableOnly
	}
	for _, model := range modelList {
		if visible(model) && model.ID == configured {
			return model.ID
		}
	}
	for _, model := range modelList {
		if visible(model) && slices.Contains(model.Aliases, configured) {
			return model.ID
		}
	}
	for _, model := range modelList {
		if visible(model) {
			return model.ID
		}
	}
	return ""
}

// runModels prints the materialized list of models the server would expose,
// without starting the server. Useful for confirming that
// integrations/gateway/env-var precedence and discovery are configured
// correctly. Custom (DB-backed) models are included only when -db is given
// explicitly; otherwise no database is opened.
func runModels(global GlobalConfig, args []string) {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: shelley [global-flags] models\n\n")
		fmt.Fprintf(fs.Output(), "Prints the built-in models Shelley would expose with the current\n")
		fmt.Fprintf(fs.Output(), "configuration (--config, env vars), without starting the server.\n")
		fmt.Fprintf(fs.Output(), "With -db, also lists the custom models stored in that database.\n")
	}
	fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(2)
	}

	logger := setupLogging(global.Debug)
	llmCfg, err := buildLLMConfig(global, logger, nil)
	if err != nil {
		logger.Error("Failed to load config", "path", global.ConfigPath, "error", err)
		os.Exit(1)
	}

	defaultID := modelsCommandDefaultID(llmCfg.DefaultModel, llmCfg.Models, global.PredictableOnly)

	var custom []generated.Model
	if global.DBPathSet {
		database := setupDatabase(global.DBPath, logger)
		defer database.Close()
		custom, err = database.GetModels(context.Background())
		if err != nil {
			logger.Error("Failed to read custom models", "path", global.DBPath, "error", err)
			os.Exit(1)
		}
	}

	printModels(os.Stdout, llmCfg.Models, defaultID, custom)
	if len(llmCfg.TranscriptionModels) == 0 {
		return
	}
	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TRANSCRIPTION MODEL\tENDPOINT\tSOURCE")
	for _, m := range llmCfg.TranscriptionModels {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", m.Model, m.Endpoint, m.Source)
	}
	tw.Flush()
}

// printModels writes the models table and count: built-in models first, then
// DB custom models. API keys are never printed.
func printModels(w io.Writer, built []models.Built, defaultID string, custom []generated.Model) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPROVIDER\tAPI TYPE\tBASE URL\tSOURCE\tDEFAULT")
	for _, m := range built {
		mark := ""
		if m.ID == defaultID {
			mark = "*"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", m.ID, m.Provider, m.APIType, m.BaseURL, m.Source, mark)
	}
	for _, m := range custom {
		fmt.Fprintf(tw, "%s\t%s\t\t%s\t%s\t\n", m.ModelID, m.ProviderType, m.Endpoint, models.SourceCustomLabel)
	}
	tw.Flush()
	fmt.Fprintf(w, "\n%d models\n", len(built)+len(custom))
}

// systemdListeners returns the listeners systemd passed by socket
// activation: LISTEN_FDS of them, starting at fd 3. It unsets the LISTEN_*
// variables, as sd_listen_fds does, so that child processes do not mistake
// themselves for socket-activated.
func systemdListeners() ([]net.Listener, error) {
	pidStr, fdsStr := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS")
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES", "LISTEN_PIDFDID"} {
		os.Unsetenv(k)
	}

	// Check LISTEN_PID matches our PID (optional but recommended)
	if pidStr != "" {
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			return nil, fmt.Errorf("invalid LISTEN_PID: %w", err)
		}
		if pid != os.Getpid() {
			return nil, fmt.Errorf("LISTEN_PID %d does not match current PID %d", pid, os.Getpid())
		}
	}

	// Get the number of file descriptors passed
	if fdsStr == "" {
		return nil, fmt.Errorf("LISTEN_FDS not set; not running under systemd socket activation")
	}
	nfds, err := strconv.Atoi(fdsStr)
	if err != nil {
		return nil, fmt.Errorf("invalid LISTEN_FDS: %w", err)
	}
	if nfds < 1 {
		return nil, fmt.Errorf("LISTEN_FDS=%d; expected at least 1", nfds)
	}

	const listenFDsStart = 3
	var listeners []net.Listener
	for fd := listenFDsStart; fd < listenFDsStart+nfds; fd++ {
		f := os.NewFile(uintptr(fd), "systemd-socket")
		if f == nil {
			return nil, fmt.Errorf("failed to create file from fd %d", fd)
		}
		listener, err := net.FileListener(f)
		f.Close() // the listener has its own copy of the descriptor
		if err != nil {
			return nil, fmt.Errorf("failed to create listener from fd %d: %w", fd, err)
		}
		listeners = append(listeners, listener)
	}
	return listeners, nil
}

// splitActivatedListeners sorts socket-activated listeners into the web
// listener and, if systemd also holds it, the CLI's Unix socket at
// socketPath. Holding that socket lets systemd start shelley for `shelley
// client` and queue its connection meanwhile, rather than the client finding
// no socket until something else has started shelley. Any further listeners,
// such as the web port's other address family, come back as extra: shelley
// has only ever served the first.
func splitActivatedListeners(listeners []net.Listener, socketPath string) (web, cli net.Listener, extra []net.Listener, err error) {
	if socketPath != "" {
		if socketPath, err = filepath.Abs(socketPath); err != nil {
			return nil, nil, nil, err
		}
	}
	for _, ln := range listeners {
		switch addr := ln.Addr(); {
		case cli == nil && socketPath != "" && addr.Network() == "unix" && addr.String() == socketPath:
			cli = ln
		case web == nil:
			web = ln
		default:
			extra = append(extra, ln)
		}
	}
	if web == nil {
		return nil, nil, nil, fmt.Errorf("no web listener among socket-activated listeners")
	}
	return web, cli, extra, nil
}

// setupChatGPTPlans enables Sign in with ChatGPT, keeping its accounts in
// the database.
func setupChatGPTPlans(registry *models.Manager, database *db.DB, logger *slog.Logger) *siwc.Manager {
	plans := siwc.NewManager(siwc.NewStore(database), siwc.NewClient(&http.Client{Timeout: time.Minute}))
	registry.SetChatGPTPlans(plans)
	if err := registry.RefreshChatGPTPlans(); err != nil {
		logger.Error("Failed to load ChatGPT plan models", "error", err)
	}
	return plans
}
