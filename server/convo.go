package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/gitstate"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/loop"
	"shelley.exe.dev/mcp"
	"shelley.exe.dev/skills"
	"shelley.exe.dev/slug"
	"shelley.exe.dev/subpub"
)

var errConversationModelMismatch = errors.New("conversation model mismatch")

// conversationRole is what a conversation is for, as recorded on its row.
type conversationRole int

const (
	roleTopLevel conversationRole = iota
	// roleSubagent is a child delegated by the subagent tool.
	roleSubagent
	// roleBtwReader is a /btw side discussion of its parent.
	roleBtwReader
	// roleWorker is an internal child such as a transcription worker.
	roleWorker
)

func conversationRoleOf(conv generated.Conversation) conversationRole {
	switch {
	case !isManagedChild(conv):
		return roleTopLevel
	case isBtwReader(conv):
		return roleBtwReader
	case db.ParseConversationOptions(conv.ConversationOptions).Kind != "":
		return roleWorker
	default:
		return roleSubagent
	}
}

func (role conversationRole) executableProfile(opts db.ConversationOptions) string {
	switch role {
	case roleTopLevel:
		return opts.Profile
	case roleSubagent:
		return opts.SubagentProfile
	default:
		return ""
	}
}

// ConversationManager manages a single active conversation
type ConversationManager struct {
	server              *Server
	conversationID      string
	conversationOptions db.ConversationOptions
	role                conversationRole
	decorateService     func(llm.Service) (llm.Service, error)
	resolveModelService func(string) (llm.Service, string, uint64, error)
	loopSourceID        string
	loopSourceRevision  uint64
	db                  *db.DB
	loop                *loop.Loop
	loopCancel          context.CancelFunc
	loopCtx             context.Context
	// loopLifecycleMu serializes loop creation and lifecycle transitions. A
	// transition releases this mutex while waiting for a loop goroutine, then
	// re-acquires and revalidates its generation before publishing teardown.
	loopLifecycleMu sync.Mutex
	// loopGeneration identifies the currently installed loop. It advances
	// before a loop is cancelled or reset, so callbacks and delayed work can
	// reject stale generations.
	loopGeneration uint64
	// loopTearingDown prevents a replacement loop from being installed while
	// cancellation/reset is waiting for the prior loop to exit. Closed once the
	// lifecycle boundary (including cancellation bookkeeping) is complete.
	loopTearingDown   bool
	loopLifecycleDone chan struct{}
	// loopDone closes after the current loop goroutine has stopped writing.
	loopDone      chan struct{}
	mu            sync.Mutex
	lastActivity  time.Time
	modelID       string
	recordMessage loop.MessageRecordFunc
	// recordTurnStartMessage records the user message that begins a turn,
	// folding the agent_working=true flip and timestamp bump into the INSERT Tx
	// (see Server.recordTurnStartMessage). The turn must not run unless this
	// succeeds: otherwise the model sees a user message the transcript never
	// records.
	recordTurnStartMessage turnStartRecordFunc
	logger                 *slog.Logger
	toolSetConfig          claudetool.ToolSetConfig
	// prepareConversationVM starts preparing the VM of a VM conversation (or a
	// subagent's parent) at each turn; see Server.prepareConversationVM.
	integrationSkills   *integrationSkillCache
	listIntegrations    integrationLister
	toolSet             *claudetool.ToolSet // created per-conversation when loop starts
	turnToolConfig      claudetool.ToolSetConfig
	turnExecutableTools []claudetool.ExecutableTool
	profileMention      func(context.Context, string) (*Profile, error)
	profileModelService func(string) (llm.Service, error)
	profileTurn         bool // guarded by mu; the current turn has an override

	subpub *subpub.SubPub[StreamResponse]
	// streamPub mirrors per-conversation events to the server-wide /api/stream2
	// subscribers. Each event is tagged with the manager's ConversationID by
	// the publish helpers below before fan-out.
	streamPub *subpub.SubPub[StreamResponse]

	// streamDeltaSeq is a per-conversation, monotonically increasing counter
	// assigned to each partial stream delta broadcast to clients (see
	// streamFlusher). It lives on the manager rather than the per-loop
	// streamFlusher so the sequence keeps increasing across loop resets
	// (cancellation, model changes, new generations) within
	// the same conversation. Clients use it to detect dropped or
	// out-of-order partial updates.
	streamDeltaSeq atomic.Int64

	// hydrateMu serializes Hydrate so concurrent callers don't race on the
	// fields it populates (cwd, modelID, conversationOptions, toolSetConfig,
	// hasConversationEvents, agentWorking) between the initial unlocked
	// hydrated-check and the final write under cm.mu.
	hydrateMu sync.Mutex
	// cwdMu serializes SetCwd. The three writes it makes (the conversation row,
	// the live toolset, the notice message) are not atomic together, so two
	// concurrent moves could otherwise interleave into a state where the row
	// says one directory and the tools are in the other.
	cwdMu                 sync.Mutex
	hydrated              bool
	hasConversationEvents bool
	// promptBuildChecked is set once a turn found the system prompt rendered
	// by this build, or rendered it again (see refreshSystemPrompt).
	promptBuildChecked bool
	cwd                string // working directory for tools
	initialWorkingDir  string
	userEmail          string // exe.dev auth email, from X-ExeDev-Email header
	serverPort         int    // TCP port the shelley server listens on, for SHELLEY_PORT/SHELLEY_URL
	serverSocket       string // Unix socket the shelley server listens on, for SHELLEY_SOCKET
	slug               string // conversation slug, for SHELLEY_CONVERSATION_SLUG

	// agentWorking tracks whether the agent is currently working.
	// This is explicitly managed and broadcast to subscribers when it changes.
	agentWorking bool

	// idleCompactionVersion invalidates callbacks even when Stop loses a race
	// with the timer. Both fields are guarded by mu.
	idleCompactionTimer   *time.Timer
	idleCompactionVersion uint64
	// idleCompacting marks the running turn as an idle compaction, whose end
	// does not re-arm idle work. Any activity clears it. Guarded by mu.
	idleCompacting bool
	// idleCompactingAwaiting is what the conversation awaited when the idle
	// compaction started, if judged. Guarded by mu.
	idleCompactingAwaiting db.TurnEnd
	// idleCompactedAt is the compactable part's estimated size (see
	// compactableTokens) when the last idle compaction ended. Guarded by mu.
	idleCompactedAt int
	// cacheWarmTimer replays cacheWarmRequest, the last successful provider
	// request, through cacheWarmService. All are guarded by mu and share
	// idleCompactionVersion.
	cacheWarmTimer    *time.Timer
	cacheWarmRequest  *llm.Request
	cacheWarmService  llm.Service
	cacheWarmModelID  string
	cacheWarmRevision uint64
	// cacheWarmTail is what the loop recorded for context after
	// cacheWarmRequest: its reply, and any tool results. After the turn, the
	// request and its tail are the next turn's prefix, which a next prompt
	// suggestion extends. Nil while the turn's requests go unreported (a
	// profile turn). Guarded by mu.
	cacheWarmTail []llm.Message
	// cancelSuggestion stops the next prompt suggestion request, if one is
	// in flight. Idle work cancellation calls it. Guarded by mu.
	cancelSuggestion  context.CancelFunc
	chapterDone       chan struct{}
	chapterRetryAfter time.Time

	// changingSettings holds queued messages back, from both the drain and
	// the running turn, while ApplySettings or StartNewGeneration interrupts
	// the turn, so they go out on the new settings or in the new generation.
	// It is set under modelSettingsMu.
	changingSettings bool

	// undrainable is the ID of the queued message that last failed to start
	// a turn, or that a failed loop left. Nothing retries it until a drain is
	// requested or another turn runs.
	undrainable string

	// draining is true while a drainPendingMessages owner is in flight. A
	// concurrent caller records drainRequested and returns the owner's drainDone
	// token; the owner makes another pass before publishing completion. This
	// prevents a ready transcription or turn-end wakeup from being lost while an
	// older drainer is returning after observing a blocked queue.
	draining       bool
	drainRequested bool
	drainDone      chan struct{}

	// modelSettingsMu serializes settings changes (ApplySettings,
	// SetThinkingLevel, EnableCompactInPlace) and StartNewGeneration with
	// each other and with manual resume. Settings persist before the loop
	// rebuild, so sharing this lock prevents resume from selecting the old
	// model while a concurrent change is between those two steps, and keeps
	// one change from writing back another's field.
	modelSettingsMu sync.Mutex
	// retryMu serializes RetryLastLLMRequest so concurrent retry POSTs don't
	// produce duplicate LLM calls or double-broadcast user_data updates.
	retryMu sync.Mutex
	// lastRetriedErrorMessageID dedupes retry double-clicks WITHOUT mutating the
	// error message row (which would reintroduce the immutability violation).
	// Guarded by cm.mu. Once a retry kicks off for a given bottom error message,
	// a second POST for the SAME message id is rejected. It naturally resets
	// because the retried turn appends a new bottom message, so a future error
	// has a different id.
	lastRetriedErrorMessageID string

	// onStateChange is called when the conversation state changes.
	// This allows the server to broadcast state changes to all subscribers.
	onStateChange func(state ConversationState)

	// onTurnStartRejected restarts queue draining after a failed turn-start
	// write rolls the manager back to idle.
	onTurnStartRejected func()
	// recordDrainedQueued records a queued item's messages and removes the item
	// from the queue in one transaction.
	recordDrainedQueued func(ctx context.Context, qm db.QueuedMessage, messages []llm.Message) (int64, error)

	// idleWaiters are closed at the next working→idle transition; see idle.
	idleWaiters []chan struct{}

	// userWaiting reports whether a user message waits for the running
	// turn's next model request, and userWaitingChanged closes when it
	// changes (see claudetool.BashTool.UserWaiting). Guarded by mu.
	userWaiting        bool
	userWaitingChanged chan struct{}
	// userWaitingMu serializes refreshUserWaiting, so the queue it last read
	// is the one userWaiting describes.
	userWaitingMu sync.Mutex

	// cancelling is true while CancelConversation is tearing down the current
	// turn; batches arriving meanwhile are dropped and nothing is injected.
	// Guarded by cm.mu.
	cancelling bool

	// compactedGeneration is the loop generation whose turn recorded an
	// in-place compaction (compact_in_place) that its history does not yet
	// reflect; takeInjectable swaps in the rebuilt history. Guarded by cm.mu.
	compactedGeneration uint64
	// keepRecentTokens is the budget of the recent part compact_in_place
	// leaves as it is.
	keepRecentTokens int
	// idleCompactionMinTokens is the estimated context size below which idle
	// compaction is skipped.
	idleCompactionMinTokens int
	// idleCompactionMinGrowth is how much the compactable part must grow
	// after an idle compaction, compacting or not, before the next is worth
	// a turn; before the first, it is the least worth one.
	idleCompactionMinGrowth int
}

// NewConversationManager constructs a manager with dependencies but defers hydration until needed.
type turnStartRecordFunc func(context.Context, llm.Message, llm.Usage, []llm.PurposedUsage) (*generated.Message, error)

func NewConversationManager(server *Server, conversationID string, database *db.DB, baseLogger *slog.Logger, toolSetConfig claudetool.ToolSetConfig, integrationSkills *integrationSkillCache, listIntegrations integrationLister, recordMessage loop.MessageRecordFunc, recordTurnStartMessage turnStartRecordFunc, onStateChange func(ConversationState), streamPub *subpub.SubPub[StreamResponse]) *ConversationManager {
	logger := baseLogger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("conversationID", conversationID)

	return &ConversationManager{
		server:                 server,
		conversationID:         conversationID,
		db:                     database,
		lastActivity:           time.Now(),
		recordMessage:          recordMessage,
		recordTurnStartMessage: recordTurnStartMessage,
		logger:                 logger,
		toolSetConfig:          toolSetConfig,
		integrationSkills:      integrationSkills,
		listIntegrations:       listIntegrations,
		subpub:                 subpub.New[StreamResponse](),
		streamPub:              streamPub,
		onStateChange:          onStateChange,
	}
}

// broadcastStream tags data with the conversation ID and fans it out to both
// the per-conversation subpub (used by the legacy /api/conversation/<id>/stream
// endpoint) and the server-wide stream (used by /api/stream2).
func (cm *ConversationManager) broadcastStream(data StreamResponse) {
	data.ConversationID = cm.conversationID
	cm.subpub.Broadcast(data)
	if cm.streamPub != nil {
		cm.streamPub.Broadcast(data)
	}
}

func (cm *ConversationManager) broadcastStreamDeltas(deltas []llm.StreamDelta) {
	if len(deltas) == 0 {
		return
	}
	for i := range deltas {
		cm.subpub.Broadcast(StreamResponse{
			ConversationID: cm.conversationID,
			StreamDelta:    &deltas[i],
		})
	}
	if cm.streamPub != nil {
		cm.streamPub.Broadcast(StreamResponse{
			ConversationID: cm.conversationID,
			streamDeltas:   deltas,
		})
	}
}

// publishStream tags data with the conversation ID and publishes to the
// per-conversation subpub at the given sequence id, also broadcasting to the
// server-wide stream. Sequence ids are per-conversation and meaningless on
// the global stream, so we Broadcast rather than Publish there.
func (cm *ConversationManager) publishStream(seqID int64, data StreamResponse) {
	data.ConversationID = cm.conversationID
	cm.subpub.Publish(seqID, data)
	if cm.streamPub != nil {
		cm.streamPub.Broadcast(data)
	}
}

// RegisterEndOfTurnHook records a webhook URL to post whenever a top-level turn ends.
func (cm *ConversationManager) RegisterEndOfTurnHook(ctx context.Context, hook db.ConversationHook) error {
	if err := cm.Hydrate(ctx); err != nil {
		return err
	}
	opts, err := cm.db.RegisterConversationHook(ctx, cm.conversationID, hook)
	if err != nil {
		return err
	}
	cm.mu.Lock()
	cm.conversationOptions = opts
	cm.mu.Unlock()
	return nil
}

// SetThinkingLevel updates the conversation's reasoning/thinking level. It
// persists the new level to the conversation's stored options and, if a loop
// is already running, updates it live so the next turn uses the new level.
// reasoning is a user-facing level name ("off", "minimal", "low", "medium",
// "high", "xhigh").
//
// An empty string is a no-op: it keeps whatever level the conversation already
// has rather than resetting to the service default. This is deliberate for the
// subagent path — a caller who omits "reasoning" on a follow-up message must
// not silently downgrade a subagent that was previously given an explicit
// level. Inheriting the parent's level happens at the tool layer
// (SubagentTool.ParentReasoning), which only reaches here with a concrete
// level, never "".
//
// modelSettingsMu serializes the whole DB-write-then-apply sequence so
// concurrent calls can't persist one level while an earlier call's in-memory
// assignment leaves conversationOptions / the loop pinned to a stale level.
func (cm *ConversationManager) SetThinkingLevel(ctx context.Context, reasoning string) error {
	if reasoning == "" {
		return nil
	}
	if err := cm.Hydrate(ctx); err != nil {
		return err
	}

	cm.modelSettingsMu.Lock()
	defer cm.modelSettingsMu.Unlock()

	cm.mu.Lock()
	if cm.conversationOptions.ThinkingLevel == reasoning {
		cm.mu.Unlock()
		return nil
	}
	cm.mu.Unlock()

	// Atomic read-modify-write of the stored options blob so a concurrent
	// mutation of a different option field (e.g. RegisterConversationHook)
	// can't clobber, or be clobbered by, this update.
	opts, err := cm.db.SetConversationThinkingLevel(ctx, cm.conversationID, reasoning)
	if err != nil {
		return err
	}

	cm.mu.Lock()
	cm.conversationOptions = opts
	loopInstance := cm.loop
	cm.mu.Unlock()

	if loopInstance != nil {
		loopInstance.SetThinkingLevel(llm.ParseThinkingLevel(reasoning))
	}
	return nil
}

// SetAgentWorking updates the agent working state, persists it to the
// conversations table (so the conversation list patch stream picks it up via
// the standard Pool.OnCommit hook), and notifies the server to broadcast.
func (cm *ConversationManager) SetAgentWorking(working bool) {
	cm.setAgentWorking(working, true)
}

// syncAgentWorking flips the in-memory flag and fires the same notifications as
// SetAgentWorking but WITHOUT writing conversations.agent_working. Use it when
// the persisted value has already been written in another transaction — e.g.
// folded into a message INSERT via CreateMessageParams.MarkAgentStart/
// MarkAgentDone — so we don't pay a second commit (and a second full
// conversation-list recompute) just to re-write a value the DB already holds.
func (cm *ConversationManager) syncAgentWorking(working bool) {
	cm.setAgentWorking(working, false)
}

func (cm *ConversationManager) setAgentWorking(working, persist bool) {
	cm.mu.Lock()
	if working {
		cm.cancelIdleCompactionLocked()
		// The queue drains again when this turn ends.
		cm.undrainable = ""
		// A turn that does not report its requests (a profile turn) must
		// not extend an earlier turn's request.
		cm.cacheWarmTail = nil
	}
	if cm.agentWorking == working {
		cm.mu.Unlock()
		return
	}
	cm.agentWorking = working
	onStateChange := cm.onStateChange
	convID := cm.conversationID
	modelID := cm.modelID
	var idleWaiters []chan struct{}
	if !working {
		idleWaiters, cm.idleWaiters = cm.idleWaiters, nil
	}
	cm.mu.Unlock()

	for _, ch := range idleWaiters {
		close(ch)
	}
	cm.logger.Debug("agent working state changed", "working", working, "persist", persist)
	if persist {
		if err := cm.db.SetConversationAgentWorking(context.Background(), convID, working); err != nil {
			cm.logger.Error("failed to persist agent working state", "error", err, "working", working)
		}
	}
	if onStateChange != nil {
		onStateChange(ConversationState{
			ConversationID: convID,
			Working:        working,
			Model:          modelID,
		})
	}
}

// idle returns a channel that is closed once the agent is not working:
// immediately if it is idle now, otherwise at the next working→idle
// transition (completion or cancellation).
func (cm *ConversationManager) idle() <-chan struct{} {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	ch := make(chan struct{})
	if !cm.agentWorking {
		close(ch)
		return ch
	}
	cm.idleWaiters = append(cm.idleWaiters, ch)
	return ch
}

// IsAgentWorking returns the current agent working state.
func (cm *ConversationManager) IsAgentWorking() bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.agentWorking
}

// tokenCounter estimates tokens for this conversation's model.
func (cm *ConversationManager) tokenCounter() tokenCounter {
	return tokenCounterFor(cm.GetModel())
}

// tools returns the tool definitions of the running loop, if any.
func (cm *ConversationManager) tools() []*llm.Tool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.toolSet == nil {
		return nil
	}
	return cm.toolSet.Tools()
}

// GetModel returns the model ID used by this conversation.
func (cm *ConversationManager) GetModel() string {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.modelID
}

// Hydrate loads conversation metadata from the database and generates a system
// prompt if one doesn't exist yet. It does NOT cache the message history;
// ensureLoop reads messages fresh from the DB when creating a loop so that
// any messages added asynchronously are always included.
func (cm *ConversationManager) Hydrate(ctx context.Context) error {
	cm.mu.Lock()
	if cm.hydrated {
		cm.lastActivity = time.Now()
		cm.mu.Unlock()
		return nil
	}
	cm.mu.Unlock()

	// Serialize Hydrate across concurrent callers. Without this, two goroutines
	// can both observe hydrated=false above, fall through, and race on the
	// non-cm.mu-guarded writes below (cwd, conversationOptions, toolSetConfig).
	// Re-check hydrated after acquiring so we don't redo work.
	cm.hydrateMu.Lock()
	defer cm.hydrateMu.Unlock()
	cm.mu.Lock()
	if cm.hydrated {
		cm.lastActivity = time.Now()
		cm.mu.Unlock()
		return nil
	}
	cm.mu.Unlock()

	conversation, err := cm.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil {
		return fmt.Errorf("conversation not found: %w", err)
	}

	// Load cwd from conversation if available - must happen before generating system prompt
	// so that the system prompt includes guidance files from the context directory
	cwd := ""
	if conversation.Cwd != nil {
		cwd = *conversation.Cwd
	}
	cm.cwd = cwd

	if conversation.Slug != nil {
		cm.slug = *conversation.Slug
	}

	// Load model from conversation if available
	var modelID string
	if conversation.Model != nil {
		modelID = *conversation.Model
	}
	cm.toolSetConfig.ModelID = modelID

	// Load conversation options
	cm.conversationOptions = db.ParseConversationOptions(conversation.ConversationOptions)

	// Set ParentConversationID on toolSetConfig so that subagent tool is included
	// in the display_data tools list when generating system prompt.
	// This is also set in ensureLoop, but must be set here for Hydrate's system prompt creation.
	cm.toolSetConfig.ParentConversationID = cm.conversationID

	// Generate system prompt if missing:
	// - For user-initiated conversations: full system prompt
	// - For subagent conversations (has parent): minimal subagent prompt
	var messages []generated.Message
	err = cm.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		messages, err = q.ListMessagesForContext(ctx, cm.conversationID)
		return err
	})
	if err != nil {
		return fmt.Errorf("failed to get conversation history: %w", err)
	}

	hasPrompt := hasSystemMessage(messages)
	initialDir := cwd
	if hasPrompt {
		initialDir = storedInitialWorkingDir(messages, cm.role == roleTopLevel && cm.toolSetConfig.VM == nil)
	}
	cm.mu.Lock()
	cm.initialWorkingDir = initialDir
	cm.mu.Unlock()

	if !hasPrompt {
		var systemMsg *generated.Message
		var err error
		if cm.role == roleBtwReader {
			systemMsg, err = cm.recreateBtwReaderSystemPrompt(ctx)
		} else if cm.role != roleTopLevel || conversation.UserInitiated {
			systemMsg, err = cm.createSystemPrompt(ctx)
		}
		if err != nil {
			return err
		}
		_ = systemMsg // persisted to DB; ensureLoop will read it
	}

	cm.mu.Lock()
	cm.hasConversationEvents = hasNonSystemMessages(messages)
	cm.lastActivity = time.Now()
	cm.hydrated = true
	cm.modelID = modelID
	// Seed agentWorking from the persisted column so a fresh manager (e.g.
	// after switching back to a conversation whose loop is still running) sees
	// the real state instead of the zero value.
	cm.agentWorking = conversation.AgentWorking
	cm.mu.Unlock()

	if modelID != "" {
		cm.logger.Info("Loaded model from conversation", "model", modelID)
	}

	return nil
}

// AcceptUserMessage starts a turn with message, recording it first. While a
// turn runs, it queues message instead: the turn takes it at its next model
// request, after the current tool round, and records it then, so the
// transcript keeps the order the model sees (a message recorded between a
// tool call and its result would split them). A turn with a settings
// override takes nothing mid-turn; the message waits for it to end.
func (cm *ConversationManager) AcceptUserMessage(ctx context.Context, service llm.Service, modelID string, message llm.Message) (bool, error) {
	if service == nil {
		return false, fmt.Errorf("llm service is required")
	}
	cm.cancelIdleCompaction()
	if svc, id, err := cm.takeProfileEdits(ctx); err != nil {
		return false, err
	} else if svc != nil {
		service, modelID = svc, id
	}

	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	if err := cm.checkProjectTurn(ctx); err != nil {
		return false, err
	}

	if err := cm.Hydrate(ctx); err != nil {
		return false, err
	}
	if err := cm.refreshSystemPrompt(ctx); err != nil {
		// The turn goes on with the prompt it has.
		cm.logger.Warn("failed to refresh system prompt", "error", err)
	}

	cm.mu.Lock()
	hadLoop := cm.loop != nil
	cm.mu.Unlock()
	if _, err := cm.recordInterruptedToolResults(ctx); err != nil {
		return false, fmt.Errorf("failed to record interrupted tool results: %w", err)
	}
	userData, err := marshalTurnUserData(ctx)
	if err != nil {
		return false, err
	}
	if err := cm.ensureLoopLocked(service, modelID); err != nil {
		return false, err
	}
	run, err := cm.prepareProfileTurn(ctx, message, userData)
	if err != nil {
		if !hadLoop {
			cm.mu.Lock()
			loopInstance := cm.loop
			cm.mu.Unlock()
			cm.discardUnstartedLoopLocked(loopInstance)
		}
		return false, err
	}

	cm.mu.Lock()
	isFirst := !cm.hasConversationEvents
	wasWorking := cm.agentWorking
	isolated := cm.profileTurn
	loopInstance := cm.loop
	recordTurnStart := cm.recordTurnStartMessage
	cm.mu.Unlock()
	// A working flag without a loop is stale (see
	// TestAcceptUserMessageClearsStaleWorkingWithoutPriorLoop): no turn would
	// take the message, so it starts one.
	if wasWorking && (hadLoop || isolated || run != nil) {
		return false, cm.queueMessageLocked(ctx, modelID, message, !isolated && run == nil)
	}

	if loopInstance == nil {
		return false, fmt.Errorf("conversation loop not initialized")
	}
	if recordTurnStart == nil {
		if !hadLoop {
			cm.discardUnstartedLoopLocked(loopInstance)
		}
		return false, fmt.Errorf("turn-start recorder not configured")
	}

	modelMessage, err := messageWithSenderProvenance(message, userData)
	if err != nil {
		if !hadLoop {
			cm.discardUnstartedLoopLocked(loopInstance)
		}
		return false, fmt.Errorf("prepare user message provenance: %w", err)
	}

	// Reserve the working state before the fallible write. Other request paths
	// use it to decide whether they can start immediately, so leaving it false
	// here lets a concurrent user/subagent send overtake this turn in the DB.
	cm.syncAgentWorking(true)

	// The loop must never receive a user message that was not committed to the
	// transcript. In particular, an HTTP disconnect can cancel this insert while
	// the conversation loop's independent context remains alive. Treat that as
	// a rejected send instead of running an invisible turn from memory.
	created, err := recordTurnStart(ctx, message, llm.Usage{}, nil)
	if err != nil {
		cm.rejectTurnStart(wasWorking && hadLoop)
		if !hadLoop {
			cm.discardUnstartedLoopLocked(loopInstance)
		}
		return false, fmt.Errorf("record user message: %w", err)
	}
	if created == nil {
		cm.rejectTurnStart(wasWorking && hadLoop)
		if !hadLoop {
			cm.discardUnstartedLoopLocked(loopInstance)
		}
		return false, fmt.Errorf("turn-start recorder returned no message")
	}
	if (turnUserDataFromContext(ctx) == nil || liveDeliveryIDFromContext(ctx) != "") && cm.showsSequenceIDs() && typedUserForLLM(message, nil) {
		modelMessage, err = messageWithSequenceID(modelMessage, derefString(created.ExternalMessageID), created.SequenceID)
		if err != nil {
			return false, fmt.Errorf("render user message: %w", err)
		}
	}

	cm.mu.Lock()
	cm.hasConversationEvents = true
	cm.profileTurn = run != nil
	cm.lastActivity = time.Now()
	cm.mu.Unlock()
	loopInstance.QueueTurn(modelMessage, run)
	if typedUserForLLM(message, userData) {
		cm.scheduleChapterIndex(created.SequenceID - 1)
	}

	return isFirst, nil
}

// rejectTurnStart restores an idle manager after a turn-start write fails.
// SetAgentWorking(false) repairs the persisted bit too, covering a recorder
// that failed after an ambiguous commit.
func (cm *ConversationManager) rejectTurnStart(keepWorking bool) {
	if keepWorking {
		return
	}
	cm.SetAgentWorking(false)
	cm.mu.Lock()
	onRejected := cm.onTurnStartRejected
	cm.mu.Unlock()
	if onRejected != nil {
		onRejected()
	}
}

// discardUnstartedLoopLocked removes a loop created for a turn that never
// started. Leaving it installed makes CancelConversation treat the rejected
// turn as active and append a bogus cancellation marker. The caller holds
// loopLifecycleMu; this returns with it held again.
func (cm *ConversationManager) discardUnstartedLoopLocked(expected *loop.Loop) {
	cm.mu.Lock()
	if cm.loop != expected {
		cm.mu.Unlock()
		return
	}
	modelID := cm.modelID
	detached := cm.detachLoopLocked()
	cm.modelID = modelID // the conversation's model outlives a rejected turn
	cm.mu.Unlock()

	cm.loopLifecycleMu.Unlock()
	detached.stop()
	cm.loopLifecycleMu.Lock()
	cm.finishLoopTeardownLocked(detached.generation)
}

// errRetryNotApplicable is returned by RetryLastLLMRequest when the latest
// message isn't a retryable error; nothing to retry.
var errRetryNotApplicable = fmt.Errorf("latest message is not a retryable error; nothing to retry")

// RetryLastLLMRequest asks the loop to re-attempt the previous LLM request.
// The error message itself remains in the conversation log — messages are an
// append-only, immutable log; partitionMessages already strips error messages
// before sending history to the LLM, so the retried request body is
// byte-identical to the failed one.
//
// The error message row is never mutated. Once the retry kicks off a new turn,
// the error is no longer the bottom-most message, so the UI stops offering the
// Retry button on its own. retryMu serializes concurrent invocations.
func (cm *ConversationManager) RetryLastLLMRequest(ctx context.Context) error {
	// Take retryMu first to serialize across concurrent retries without
	// holding cm.mu (which would block unrelated message recording and
	// state changes for the duration of the DB update + broadcast).
	cm.retryMu.Lock()
	defer cm.retryMu.Unlock()
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	if err := cm.checkProjectTurn(ctx); err != nil {
		return err
	}

	cm.mu.Lock()
	loopInstance := cm.loop
	logger := cm.logger
	conversationID := cm.conversationID
	database := cm.db
	cm.mu.Unlock()

	if loopInstance == nil {
		return fmt.Errorf("no active loop to retry")
	}
	// An error is retryable once it has ended its turn. A subagent's turn
	// goes on to report its error to the parent, and a retry queued behind
	// that would run after the turn ends, as if the agent were idle.
	if cm.IsAgentWorking() {
		return errRetryNotApplicable
	}

	latest, err := database.GetLatestActionableMessage(ctx, conversationID)
	if err != nil {
		return fmt.Errorf("failed to load latest message: %w", err)
	}
	if latest.Type != string(db.MessageTypeError) {
		return errRetryNotApplicable
	}

	// Read (never write) user_data to honor the retryable gate. A
	// non-retryable error must not start a new turn.
	ud := map[string]any{}
	if latest.UserData != nil && *latest.UserData != "" {
		if err := json.Unmarshal([]byte(*latest.UserData), &ud); err != nil {
			return fmt.Errorf("failed to parse error message user_data: %w", err)
		}
	}
	if retryable, _ := ud["retryable"].(bool); !retryable {
		return errRetryNotApplicable
	}
	if err := cm.checkProfileResume(ctx, latest.SequenceID); err != nil {
		return err
	}

	// Dedupe double-clicks: if we already kicked off a retry for THIS bottom
	// error message, don't fire a second loop.Retry(). retryMu serializes us,
	// but without this both POSTs would pass the bottom-retryable-error gate
	// (no new message has been appended yet) and call Retry() twice.
	cm.mu.Lock()
	if cm.lastRetriedErrorMessageID == latest.MessageID {
		cm.mu.Unlock()
		return errRetryNotApplicable
	}
	cm.lastRetriedErrorMessageID = latest.MessageID
	cm.mu.Unlock()

	logger.Info("retrying last LLM request", "message_id", latest.MessageID)

	cm.SetAgentWorking(true)
	cm.server.seeTurnEnd(cm.conversationID, math.MaxInt64) // as a message would
	loopInstance.Retry()
	return nil
}

// errNotRefusal is returned by ContinueAfterRefusal when the latest message is
// not a stop_reason=refusal error, so there is nothing to continue past.
var errNotRefusal = fmt.Errorf("latest message is not a refusal; nothing to continue")

// ContinueAfterRefusal handles the choose-another-model affordance a refusal
// error offers in the UI. A refusal is deliberately non-retryable
// (re-running the identical request on the SAME model just refuses again), but
// switching to a more capable model and re-issuing the request usually
// succeeds. This applies the requested model/reasoning change (recording the
// usual modelchange marker) and then re-fires the LLM request against the new
// model. The refusal error row is never mutated; like a retry it is excluded
// from context, so the new model sees the same request that was refused.
//
// service/modelID name the model to switch to and build the loop with;
// models name them in the marker. retryMu serializes this against
// concurrent retries/continues.
func (cm *ConversationManager) ContinueAfterRefusal(ctx context.Context, models []ModelInfo, switchModel func(ConversationSettings) (ConversationSettings, error), service llm.Service, modelID string) error {
	if service == nil {
		return fmt.Errorf("llm service is required")
	}

	cm.retryMu.Lock()
	defer cm.retryMu.Unlock()

	// As with RetryLastLLMRequest, a refusal can be continued past once it
	// has ended its turn; check before switching models, which would stop
	// the turn.
	if cm.IsAgentWorking() {
		return errNotRefusal
	}

	cm.mu.Lock()
	logger := cm.logger
	conversationID := cm.conversationID
	database := cm.db
	cm.mu.Unlock()

	latest, err := database.GetLatestActionableMessage(ctx, conversationID)
	if err != nil {
		return fmt.Errorf("failed to load latest message: %w", err)
	}
	if latest.Type != string(db.MessageTypeError) {
		return errNotRefusal
	}
	// Only refusal errors offer the continue-on-another-model affordance. A
	// generic (llm_request) error uses the ordinary Retry path instead.
	ud := map[string]any{}
	if latest.UserData != nil && *latest.UserData != "" {
		if err := json.Unmarshal([]byte(*latest.UserData), &ud); err != nil {
			return fmt.Errorf("failed to parse error message user_data: %w", err)
		}
	}
	if errType, _ := ud["error_type"].(string); errType != string(llm.ErrorTypeRefusal) {
		return errNotRefusal
	}

	// Dedupe double-clicks without committing the switch yet: if we've already
	// continued past THIS bottom refusal, bail. The stamp itself is written last
	// (just before Retry), after all fallible work, so a Hydrate/ensureLoop
	// failure doesn't permanently wedge a second attempt.
	cm.mu.Lock()
	alreadyContinued := cm.lastRetriedErrorMessageID == latest.MessageID
	cm.mu.Unlock()
	if alreadyContinued {
		return errNotRefusal
	}

	// Switch models first (records the modelchange marker and resets the loop
	// so the next build uses the new model); a no-op if already on it.
	applied, err := cm.ApplySettings(ctx, models, switchModel)
	if err != nil {
		return fmt.Errorf("failed to switch model before continuing: %w", err)
	}
	// The model as applied, which may be spelled as stored.
	modelID = applied.Model

	// Rebuild the loop against the new model and re-fire the refused request.
	// This is a lifecycle operation: once the lock is held, cancellation/reset
	// cannot replace the loop between selecting it and Retry().
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	if err := cm.checkProjectTurn(ctx); err != nil {
		return err
	}
	// Turns start under this lock, so none starts from here on, but one may
	// have started, or even run, since the checks above (a queued message
	// draining, say). Continuing would then re-fire a request beside it, or
	// after it, rather than the refused one.
	if cm.IsAgentWorking() {
		return errNotRefusal
	}
	if ran, err := cm.turnRecordedSince(ctx, latest.SequenceID); err != nil {
		return fmt.Errorf("failed to load messages since the refusal: %w", err)
	} else if ran {
		return errNotRefusal
	}
	cm.mu.Lock()
	profileTurn, previousLoop := cm.profileTurn, cm.loop
	cm.mu.Unlock()
	if profileTurn {
		cm.discardUnstartedLoopLocked(previousLoop)
	}
	if err := cm.Hydrate(ctx); err != nil {
		return fmt.Errorf("failed to hydrate before continuing: %w", err)
	}
	if err := cm.ensureLoopLocked(service, modelID); err != nil {
		return fmt.Errorf("failed to build loop before continuing: %w", err)
	}

	cm.mu.Lock()
	loopInstance := cm.loop
	// Stamp the dedup marker now that all fallible setup has succeeded, mirroring
	// RetryLastLLMRequest's ordering (stamp immediately before Retry).
	cm.lastRetriedErrorMessageID = latest.MessageID
	cm.mu.Unlock()
	if loopInstance == nil {
		return fmt.Errorf("conversation loop not initialized")
	}

	logger.Info("continuing after refusal on new model", "message_id", latest.MessageID, "model", modelID)
	cm.SetAgentWorking(true)
	cm.server.seeTurnEnd(cm.conversationID, math.MaxInt64) // as a message would
	loopInstance.Retry()
	return nil
}

// turnRecordedSince reports whether a turn has recorded anything after the
// message with the given sequence ID. Rows recorded outside turns, such as a
// settings change's marker and system prompt, don't count.
func (cm *ConversationManager) turnRecordedSince(ctx context.Context, sequenceID int64) (bool, error) {
	var rows []generated.Message
	err := cm.db.Pool().Rx(ctx, func(ctx context.Context, rx *db.Rx) error {
		var err error
		rows, err = generated.New(rx.Conn()).ListMessagesSince(ctx, generated.ListMessagesSinceParams{ConversationID: cm.conversationID, SequenceID: sequenceID})
		return err
	})
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(m generated.Message) bool {
		switch db.MessageType(m.Type) {
		case db.MessageTypeUser, db.MessageTypeAgent, db.MessageTypeTool, db.MessageTypeError:
			return true
		}
		return false
	}), nil
}

// ResumeInterruptedTurn re-fires the persisted request for a newly created BTW
// reader. The caller has just chosen and stored its model, so there is no
// pre-existing model-setting request to reconcile.
func (cm *ConversationManager) ResumeInterruptedTurn(ctx context.Context, service llm.Service, modelID string) error {
	if service == nil {
		return fmt.Errorf("llm service is required")
	}
	return cm.resumeInterruptedTurn(ctx, interruptedResumeTrusted, nil, func() (llm.Service, string, error) {
		return service, modelID, nil
	}, nil)
}

var errInterruptedTurnNotApplicable = errors.New("conversation has no interrupted turn to resume")

type interruptedResumeValidation uint8

const (
	interruptedResumeTrusted interruptedResumeValidation = iota
	interruptedResumeWorking
	interruptedResumeMarked
)

func (cm *ConversationManager) currentModelResolver(defaultModelID string, serviceForModel func(string) (llm.Service, error)) func() (llm.Service, string, error) {
	return func() (llm.Service, string, error) {
		modelID := cm.GetModel()
		if modelID == "" {
			modelID = defaultModelID
		}
		service, err := serviceForModel(modelID)
		return service, modelID, err
	}
}

// ResumeInterruptedTurnAfterUpgrade claims the durable startup version under
// model/lifecycle serialization. A fresh user turn changes that version before
// this worker can claim it; a concurrent model switch either happens afterward
// and cancels this turn, or happens first and makes the claim a no-op. The
// warning is recorded immediately before Retry.
func (cm *ConversationManager) ResumeInterruptedTurnAfterUpgrade(ctx context.Context, resume db.UpgradeResume, defaultModelID string, serviceForModel func(string) (llm.Service, error), warning string) error {
	if resume.ConversationID != cm.conversationID {
		return fmt.Errorf("upgrade resume token is for conversation %s, not %s", resume.ConversationID, cm.conversationID)
	}
	if serviceForModel == nil {
		return fmt.Errorf("llm service resolver is required")
	}
	return cm.resumeInterruptedTurn(ctx, interruptedResumeWorking, &resume, cm.currentModelResolver(defaultModelID, serviceForModel), func() error {
		return cm.recordWarning(ctx, warning)
	})
}

// ContinueInterruptedTurn is the user-triggered counterpart. It validates
// under the loop lifecycle lock that the conversation is idle, top-level, and
// still carries an unresolved startup interruption bit, making repeated clicks
// and races with a normal send harmless. Model selection also happens under
// modelSettingsMu, after Hydrate, so a concurrent /model request either finishes
// first or cancels this resumed turn afterward; it cannot leave the DB and loop
// on different models.
func (cm *ConversationManager) ContinueInterruptedTurn(ctx context.Context, defaultModelID string, serviceForModel func(string) (llm.Service, error)) error {
	if serviceForModel == nil {
		return fmt.Errorf("llm service resolver is required")
	}
	return cm.resumeInterruptedTurn(ctx, interruptedResumeMarked, nil, cm.currentModelResolver(defaultModelID, serviceForModel), nil)
}

// resumeInterruptedTurn persists results for orphaned tool calls before loading
// the request. retryMu serializes it against retry/continue affordances.
func (cm *ConversationManager) resumeInterruptedTurn(ctx context.Context, validation interruptedResumeValidation, upgradeResume *db.UpgradeResume, resolveService func() (llm.Service, string, error), beforeResume func() error) (returnErr error) {
	if validation == interruptedResumeWorking && upgradeResume == nil {
		return fmt.Errorf("upgrade resume token is required")
	}
	cm.retryMu.Lock()
	defer cm.retryMu.Unlock()
	cm.modelSettingsMu.Lock()
	defer cm.modelSettingsMu.Unlock()
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	if err := cm.checkProjectTurn(ctx); err != nil {
		return err
	}
	if validation == interruptedResumeWorking {
		defer func() {
			if returnErr == nil || errors.Is(returnErr, errInterruptedTurnNotApplicable) {
				return
			}
			if err := cm.recoverFailedUpgradeResume(ctx, *upgradeResume); err != nil {
				returnErr = errors.Join(returnErr, fmt.Errorf("failed to preserve interrupted turn for manual recovery: %w", err))
			}
		}()
	}

	var resumedErrorMessageID string
	var resumedErrorSequenceID int64
	switch validation {
	case interruptedResumeWorking:
		latest, err := cm.db.GetLatestActionableMessage(ctx, cm.conversationID)
		if err != nil {
			return fmt.Errorf("failed to load latest message before upgrade resume: %w", err)
		}
		if latest.Type == string(db.MessageTypeError) {
			cm.mu.Lock()
			alreadyRetried := cm.lastRetriedErrorMessageID == latest.MessageID
			cm.mu.Unlock()
			if alreadyRetried {
				return errInterruptedTurnNotApplicable
			}
			resumedErrorMessageID = latest.MessageID
			resumedErrorSequenceID = latest.SequenceID
		}
		claimed, err := cm.db.ClaimUpgradeInterruptedTurn(ctx, *upgradeResume)
		if err != nil {
			return fmt.Errorf("failed to claim upgrade-interrupted turn: %w", err)
		}
		if !claimed {
			if err := cm.syncPersistedAgentWorking(ctx); err != nil {
				return fmt.Errorf("failed to synchronize rejected upgrade resume: %w", err)
			}
			return errInterruptedTurnNotApplicable
		}
	case interruptedResumeMarked:
		conversation, err := cm.db.GetConversationByID(ctx, cm.conversationID)
		if err != nil {
			return fmt.Errorf("failed to load conversation before resuming: %w", err)
		}
		if conversation.AgentWorking || conversation.ParentConversationID != nil || !conversation.TurnInterrupted {
			return errInterruptedTurnNotApplicable
		}
		latest, err := cm.db.GetLatestActionableMessage(ctx, cm.conversationID)
		if err != nil {
			return fmt.Errorf("failed to load latest message before resuming: %w", err)
		}
		if latest.Type == string(db.MessageTypeError) {
			resumedErrorMessageID = latest.MessageID
			resumedErrorSequenceID = latest.SequenceID
		}
	}

	if err := cm.checkProfileResume(ctx, resumedErrorSequenceID); err != nil {
		return err
	}
	if err := cm.Hydrate(ctx); err != nil {
		return fmt.Errorf("failed to hydrate before resuming: %w", err)
	}
	service, modelID, err := resolveService()
	if err != nil {
		return fmt.Errorf("failed to resolve model %q before resuming: %w", modelID, err)
	}
	if service == nil {
		return fmt.Errorf("llm service is required")
	}
	if validation != interruptedResumeTrusted {
		result, err := cm.recordInterruptedToolResults(ctx)
		if err != nil {
			return fmt.Errorf("failed to record interrupted tool results: %w", err)
		}
		if validation == interruptedResumeWorking && result != nil {
			// Our result advances the turn version; later user input still
			// invalidates recovery because it gets a different sequence.
			upgradeResume.MaxUserSequenceID = result.SequenceID
		}
	}
	if err := cm.ensureLoopLocked(service, modelID); err != nil {
		return fmt.Errorf("failed to build loop before resuming: %w", err)
	}

	cm.mu.Lock()
	loopInstance := cm.loop
	logger := cm.logger
	cm.mu.Unlock()
	if loopInstance == nil {
		return fmt.Errorf("conversation loop not initialized")
	}

	if validation == interruptedResumeWorking {
		finished, err := cm.db.FinishUpgradeInterruptedTurn(ctx, cm.conversationID)
		if err != nil {
			return fmt.Errorf("failed to finish upgrade-interrupted turn claim: %w", err)
		}
		if !finished {
			if err := cm.syncPersistedAgentWorking(ctx); err != nil {
				return fmt.Errorf("failed to synchronize lost upgrade resume claim: %w", err)
			}
			return errInterruptedTurnNotApplicable
		}
	}
	if beforeResume != nil {
		if err := beforeResume(); err != nil {
			return fmt.Errorf("failed to prepare interrupted turn resume: %w", err)
		}
	}
	if validation == interruptedResumeMarked {
		claimed, err := cm.db.ClaimInterruptedTurn(ctx, cm.conversationID)
		if err != nil {
			return fmt.Errorf("failed to claim interrupted turn: %w", err)
		}
		if !claimed {
			return errInterruptedTurnNotApplicable
		}
		cm.syncAgentWorking(true)
	} else if validation == interruptedResumeTrusted {
		cm.SetAgentWorking(true)
	}
	if resumedErrorMessageID != "" {
		cm.mu.Lock()
		cm.lastRetriedErrorMessageID = resumedErrorMessageID
		cm.mu.Unlock()
	}

	logger.Info("resuming interrupted turn", "model", modelID)
	loopInstance.Retry()
	return nil
}

func (cm *ConversationManager) recordInterruptedToolResults(ctx context.Context) (*generated.Message, error) {
	result, err := cm.db.RecordInterruptedToolResults(ctx, cm.conversationID)
	if err != nil {
		return nil, err
	}
	if result != nil {
		cm.publishStream(result.SequenceID, StreamResponse{
			Messages: toAPIMessages([]generated.Message{*result}),
		})
	}
	return result, nil
}

// HasQueuedTranscription reports whether a transcription, sent for immediate
// delivery but still processing (or failed), is queued.
func (cm *ConversationManager) HasQueuedTranscription(ctx context.Context) (bool, error) {
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	return slices.ContainsFunc(queued, func(qm db.QueuedMessage) bool { return qm.Kind == db.QueuedMessageKindTranscription }), err
}

// QueueTranscription persists a transcription item. Unlike QueueMessage it
// never drains immediately: until the item is ready it blocks every later
// queued message, and only its ready transition (see drainQueueIfIdle) makes
// it deliverable.
func (cm *ConversationManager) QueueTranscription(ctx context.Context, qm db.QueuedMessage) (db.QueuedMessage, error) {
	cm.cancelIdleCompaction()
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()

	_, queued, err := cm.db.CreateQueuedTranscription(ctx, cm.conversationID, qm, takeSentDraft(ctx, cm.conversationID))
	if err != nil {
		return db.QueuedMessage{}, err
	}
	cm.Touch()
	go cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	return queued, nil
}

// drainQueueIfIdle starts the queue drainer unless a running turn will start
// it when it ends.
func (cm *ConversationManager) drainQueueIfIdle() {
	cm.mu.Lock()
	needsDrain := !cm.agentWorking
	cm.undrainable = "" // either drain retries it
	cm.mu.Unlock()
	if needsDrain {
		go cm.drainPendingMessages()
	}
}

// syncPersistedAgentWorking repairs a manager whose startup hydration raced a
// cancellation or fresh turn before its automatic-resume claim. The transition
// is bookkeeping, not completion, so suppress subagent done callbacks.
func (cm *ConversationManager) syncPersistedAgentWorking(ctx context.Context) error {
	conversation, err := cm.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	cm.mu.Lock()
	wasCancelling := cm.cancelling
	cm.cancelling = true
	cm.mu.Unlock()
	cm.syncAgentWorking(conversation.AgentWorking)
	cm.mu.Lock()
	cm.cancelling = wasCancelling
	cm.mu.Unlock()
	return nil
}

// recoverFailedUpgradeResume runs under retryMu, modelSettingsMu, and
// loopLifecycleMu. It converts the stale working row to the same durable manual
// recovery state as an ordinary restart and removes any loop built but not
// started before setup failed.
func (cm *ConversationManager) recoverFailedUpgradeResume(ctx context.Context, resume db.UpgradeResume) error {
	marked, err := cm.db.MarkUpgradeResumeInterrupted(ctx, resume)
	if err != nil {
		return err
	}
	if !marked {
		return cm.syncPersistedAgentWorking(ctx)
	}

	cm.mu.Lock()
	wasCancelling := cm.cancelling
	cm.cancelling = true
	loopInstance := cm.loop
	cm.mu.Unlock()
	cm.syncAgentWorking(false)
	cm.mu.Lock()
	cm.cancelling = wasCancelling
	cm.mu.Unlock()

	if loopInstance != nil {
		cm.discardUnstartedLoopLocked(loopInstance)
	}
	return nil
}

// QueueMessage appends a user message to the conversation's queued_messages
// JSON array (the single source of truth for queued user input) and holds it
// for delivery after the current agent turn completes. It
// does NOT create a messages row — the message becomes a real, immutable row
// only when it drains. The append bumps updated_at, which re-sorts the
// conversation and fires the conversation-list patch + per-conversation
// broadcast so the new queued entry reaches subscribers via stream2 diffs.
func (cm *ConversationManager) QueueMessage(ctx context.Context, modelID string, message llm.Message) error {
	return cm.queueMessage(ctx, modelID, message, false)
}

// InjectMessage queues message like QueueMessage, but a running turn takes
// it at its next LLM round instead of after the turn ends.
func (cm *ConversationManager) InjectMessage(ctx context.Context, modelID string, message llm.Message) error {
	return cm.queueMessage(ctx, modelID, message, true)
}

func (cm *ConversationManager) queueMessage(ctx context.Context, modelID string, message llm.Message, midTurn bool) error {
	cm.cancelIdleCompaction()

	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	return cm.queueMessageLocked(ctx, modelID, message, midTurn)
}

func (cm *ConversationManager) queueMessageLocked(ctx context.Context, modelID string, message llm.Message, midTurn bool) error {
	s := cm.server
	if data, ok := turnUserDataFromContext(ctx).(backgroundJobUserData); ok && data.CheckIn {
		allowed, err := cm.backgroundCheckInAllowed(ctx, data.BackgroundJobID)
		if err != nil || !allowed {
			return err
		}
		queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
		if err != nil {
			return err
		}
		for _, qm := range queued {
			var existing backgroundJobUserData
			if json.Unmarshal(qm.UserData, &existing) == nil && existing.CheckIn && existing.BackgroundJobID == data.BackgroundJobID {
				return nil
			}
		}
	}
	// A subagent report must not slip between Stop's initial check and its
	// queue clear. Stop raises this fence before taking the same lifecycle
	// lock; whichever obtains it first determines whether the report lands
	// before Stop (and gets cleared) or is rejected afterward.
	if source, ok := turnUserDataFromContext(ctx).(senderMessageUserData); ok && source.SenderRelationship == senderRelationshipSubagent {
		s.mu.Lock()
		stopped := s.stoppedParents[cm.conversationID]
		s.mu.Unlock()
		if stopped {
			return fmt.Errorf("parent conversation %s was stopped", cm.conversationID)
		}
	}

	llmJSON, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("failed to marshal queued message: %w", err)
	}
	userData, err := marshalTurnUserData(ctx)
	if err != nil {
		return fmt.Errorf("failed to marshal queued user data: %w", err)
	}
	qm := db.QueuedMessage{
		ID:                uuid.New().String(),
		Llm:               llmJSON,
		CreatedAt:         time.Now().UTC(),
		Model:             modelID,
		UserEmail:         userEmailFromContext(ctx),
		UserData:          userData,
		Inject:            midTurn,
		ExternalMessageID: externalMessageIDFromContext(ctx),
		ReplyID:           replyIDFromContext(ctx),
	}
	if _, err := s.db.AppendQueuedMessage(ctx, cm.conversationID, qm, takeSentDraft(ctx, cm.conversationID)); err != nil {
		return fmt.Errorf("failed to append queued message: %w", err)
	}
	if turnUserDataFromContext(ctx) == nil || liveDeliveryIDFromContext(ctx) != "" {
		s.resumeParentCompletions(cm.conversationID)
	}
	cm.refreshUserWaiting(ctx)
	cm.Touch()
	cm.logger.Info("Queued user message", "queued_id", qm.ID, "midTurn", midTurn)
	// Before notifying, which settles turn ends: the queue is to drain.
	cm.drainQueueIfIdle()

	// Broadcast the updated conversation (with the new queued_messages array)
	// to per-conversation subscribers. The list-patch stream is refreshed
	// automatically by the Pool.OnCommit hook fired by the append's Tx.
	go s.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	return nil
}

// userMessageWaiting reports whether a user message waits for the running
// turn's next model request, and returns a channel closed when that changes.
func (cm *ConversationManager) userMessageWaiting() (bool, <-chan struct{}) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.userWaitingChanged == nil {
		cm.userWaitingChanged = make(chan struct{})
	}
	return cm.userWaiting, cm.userWaitingChanged
}

// refreshUserWaiting sets userMessageWaiting: whether the queue holds a
// user message that takeInjectable would take. takeInjectable refreshes
// before each model request, and so does each queue change that can come
// while a turn runs tools; others, such as the turn-end drain, leave a
// stale state for the next request to correct.
func (cm *ConversationManager) refreshUserWaiting(ctx context.Context) {
	cm.userWaitingMu.Lock()
	defer cm.userWaitingMu.Unlock()
	// The queue changed whether or not the caller is still interested.
	ctx = context.WithoutCancel(ctx)
	waiting, err := cm.userMessageQueued(ctx)
	if err != nil {
		cm.logger.Error("Failed to read the queue for a waiting user message", "error", err)
		return
	}
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if waiting != cm.userWaiting {
		cm.userWaiting = waiting
		if cm.userWaitingChanged != nil {
			close(cm.userWaitingChanged)
			cm.userWaitingChanged = nil
		}
	}
}

func (cm *ConversationManager) userMessageQueued(ctx context.Context) (bool, error) {
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	if err != nil {
		return false, err
	}
	cm.mu.Lock()
	profileTurn := cm.profileTurn
	cm.mu.Unlock()
	injectable, err := cm.injectable(ctx, queued, profileTurn)
	if err != nil {
		return false, err
	}
	for _, qm := range injectable {
		var user llm.Message
		if err := json.Unmarshal(qm.Llm, &user); err != nil {
			return false, err
		}
		if typedUserForLLM(user, qm.UserData) {
			return true, nil
		}
	}
	return false, nil
}

// injectable returns, in queue order, the queued messages a running turn
// accepts: those queued by InjectMessage and ready transcriptions.
func (cm *ConversationManager) injectable(ctx context.Context, queued []db.QueuedMessage, profileTurn bool) ([]db.QueuedMessage, error) {
	var out []db.QueuedMessage
	mentionPending := false
	for _, qm := range queued {
		// An unfinished transcription holds everything sent after it.
		if qm.Kind == db.QueuedMessageKindTranscription {
			if qm.State != db.QueuedMessageStateReady {
				break
			}
		} else if !qm.Inject {
			continue
		}
		if cm.profileMention != nil {
			var user llm.Message
			if err := json.Unmarshal(qm.Llm, &user); err != nil {
				return nil, err
			}
			if typedUserForLLM(user, qm.UserData) {
				if profileTurn || mentionPending {
					continue
				}
				profile, err := cm.profileMention(ctx, messageText(user))
				// Resolve mentioned settings at their own turn boundary.
				if err != nil || profile != nil {
					mentionPending = true
					continue
				}
			}
		}
		out = append(out, qm)
	}
	return out, nil
}

// takeInjectable records the queued messages a running turn accepts — those
// queued by InjectMessage and ready transcriptions — and returns them, in queue order, for mid-turn
// splicing into the running loop (see loop.Config.InjectMessages). Returning
// nil leaves the turn untouched.
//
// Recording BEFORE returning keeps DB sequence order identical to the
// in-memory splice point: the messages land between the tool round that just
// finished and the assistant response that reacts to it. A message whose
// record fails stays queued for the turn-end drain; one the user removed from
// the queue meanwhile is skipped.
//
// While cancelling or changing settings, injection is skipped entirely (the
// user is taking over); cancellation clears the messages, a settings change
// leaves them queued for its drain. The check and the record below are not
// atomic — a cancel can start in between — but that check-then-act window is
// the same one drainPendingMessages already has: a validly-paired
// notification may land moments after the cutoff.
func (cm *ConversationManager) takeInjectable(ctx context.Context, generation uint64, nudger *contextNudger) (loop.Injection, error) {
	// This callback runs inside a loop goroutine. Never wait for an in-progress
	// teardown here: cancellation is waiting for this goroutine to exit. Taking
	// the lifecycle lock only long enough to validate/record makes the winner
	// deterministic—either injection commits before cancellation begins, or the
	// stale loop injects nothing.
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()

	cm.mu.Lock()
	stale := cm.loopTearingDown || cm.loop == nil || cm.loopGeneration != generation ||
		cm.cancelling || cm.changingSettings
	compacted := !stale && cm.compactedGeneration == generation
	profileTurn := cm.profileTurn
	if compacted {
		cm.compactedGeneration = 0
	}
	cm.mu.Unlock()
	if stale {
		return loop.Injection{}, nil
	}

	// WithoutCancel: ctx is the loop's context; a concurrent cancellation
	// must not abort an insert halfway and silently eat the message. The
	// recorded rows remain valid history either way — hydration picks them
	// up even if the turn dies before the next LLM round sends them.
	ctx = context.WithoutCancel(ctx)
	defer cm.refreshUserWaiting(ctx)
	var inj loop.Injection
	if compacted {
		// compact_in_place recorded a compaction during this turn. The record
		// and every row so far are persisted, so rebuild from the DB.
		var rows []generated.Message
		if err := cm.db.Queries(ctx, func(q *generated.Queries) error {
			var err error
			rows, err = q.ListMessagesForContext(ctx, cm.conversationID)
			return err
		}); err != nil {
			return inj, fmt.Errorf("reload compacted history: %w", err)
		}
		// The system prompt may have been refreshed with it.
		history, system, err := cm.partitionMessages(rows)
		if err != nil {
			return inj, fmt.Errorf("rebuild compacted history: %w", err)
		}
		inj.History, inj.System = history, system
	}
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	if err != nil {
		cm.logger.Error("Failed to read queued messages for injection", "error", err)
		queued = nil
	}
	queued, err = cm.filterAutomaticWakeups(ctx, queued)
	if err != nil {
		return inj, err
	}
	injectable, err := cm.injectable(ctx, queued, profileTurn)
	if err != nil {
		return inj, err
	}
	for _, qm := range injectable {
		_, fed, _, err := cm.recordQueued(ctx, qm)
		switch {
		case errors.Is(err, db.ErrQueuedMessageNotFound):
			cm.logger.Info("Skipping cancelled queued message", "queued_id", qm.ID)
		case err != nil:
			cm.logger.Error("Failed to record injected user message; leaving it queued", "queued_id", qm.ID, "error", err)
		default:
			cm.logger.Info("Injected user message mid-turn", "queued_id", qm.ID)
			inj.Messages = append(inj.Messages, fed)
		}
	}
	// Right after a compaction the nudger only knows the size from before
	// it; the next response reports the new one.
	// An idle compaction turn has its nudge already: the size it crosses is
	// taken, not nudged again.
	if nudger != nil && !compacted && !profileTurn {
		if size, ok := nudger.take(); ok && !cm.isIdleCompacting() {
			nudge, err := cm.recordContextNudge(ctx, size)
			if err != nil {
				return inj, err
			}
			inj.Messages = append(inj.Messages, nudge)
		}
	}
	return inj, nil
}

// CancelQueuedMessages clears the conversation's queued_messages array.
func (cm *ConversationManager) CancelQueuedMessages(ctx context.Context) (*generated.Conversation, error) {
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	conv, err := cm.db.ClearQueuedMessages(ctx, cm.conversationID)
	if err != nil {
		return nil, err
	}
	cm.logger.Info("Cancelled queued messages")
	cm.refreshUserWaiting(ctx)
	go cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	return conv, nil
}

// CancelQueuedMessage removes a single queued message by its QueuedMessage id.
// Used by the per-ghost cancel affordance in the UI. Removing a pending
// transcription can unblock the messages queued behind it.
func (cm *ConversationManager) CancelQueuedMessage(ctx context.Context, queuedID string) (*generated.Conversation, error) {
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	conv, err := cm.db.RemoveQueuedMessages(ctx, cm.conversationID, queuedID)
	if err != nil {
		return nil, err
	}
	cm.logger.Info("Cancelled queued message", "queued_id", queuedID)
	cm.refreshUserWaiting(ctx)
	go cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	cm.drainQueueIfIdle()
	return conv, nil
}

// recordQueued turns a queued item into immutable message rows and removes it
// from the queue in one transaction, so a crash cannot leave an array entry
// that a later drain would feed twice. A ready transcription records its audit
// pair too, but only the transcript reaches the model. It returns the user
// message as recorded and as fed to the model, with sender provenance.
func (cm *ConversationManager) recordQueued(ctx context.Context, qm db.QueuedMessage) (user, fed llm.Message, sequenceID int64, err error) {
	var messages []llm.Message
	if qm.Kind == db.QueuedMessageKindTranscription {
		if messages, err = readyTranscriptionMessages(qm); err != nil {
			return user, fed, 0, fmt.Errorf("failed to decode queued transcription %s: %w", qm.ID, err)
		}
	} else {
		if err := json.Unmarshal(qm.Llm, &user); err != nil {
			return user, fed, 0, fmt.Errorf("failed to decode queued message %s: %w", qm.ID, err)
		}
		messages = []llm.Message{user}
	}
	user = messages[len(messages)-1]
	if fed, err = messageWithSenderProvenance(user, qm.UserData); err != nil {
		return user, fed, 0, err
	}
	sequenceID, err = cm.recordDrainedQueued(ctx, qm, messages)
	if err != nil {
		return user, fed, 0, err
	}
	if cm.showsSequenceIDs() && typedUserForLLM(user, qm.UserData) {
		fed, err = messageWithSequenceID(fed, qm.ExternalMessageID, sequenceID)
	}
	return user, fed, sequenceID, err
}

// messageText concatenates a message's text blocks.
func messageText(message llm.Message) string {
	var b strings.Builder
	for _, content := range message.Content {
		if content.Type == llm.ContentTypeText {
			b.WriteString(content.Text)
		}
	}
	return b.String()
}

// generateSlugAsync names the conversation after its first user text in the
// background. The usage marker is published first: it owns a real
// sequence_id, so a client that never sees it observes a hole and throws away
// its cached history. It is published even when slug assignment failed, since
// the row exists regardless. Empty source text (a message with no text blocks)
// is skipped: there is nothing to name the conversation after.
func (s *Server) generateSlugAsync(conversationID, source, modelID string) {
	if source == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		_, marker, err := slug.GenerateSlug(ctx, s.llmManager, s.db, s.logger, conversationID, source, modelID)
		if marker != nil {
			s.notifySubscribers(ctx, conversationID, *marker)
		}
		if err != nil {
			s.logger.Warn("Failed to generate slug for conversation", "conversationID", conversationID, "error", err)
			return
		}
		go s.notifySubscribers(context.Background(), conversationID)
	}()
}

// drainPendingMessages feeds the conversation's durable queued_messages to
// the loop in FIFO order. Must be called when agentWorking transitions to false
// (and after a settings change releases changingSettings).
func (cm *ConversationManager) drainPendingMessages() <-chan struct{} {
	owner, done := cm.beginPendingDrain()
	if !owner {
		return done
	}
	for {
		cm.drainPendingMessagesOwned()
		if !cm.finishPendingDrainPass(done) {
			return done
		}
	}
}

// beginPendingDrain claims draining ownership or coalesces a wakeup onto the
// active owner. The returned channel closes after all coalesced passes finish.
func (cm *ConversationManager) beginPendingDrain() (bool, chan struct{}) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.draining {
		cm.drainRequested = true
		return false, cm.drainDone
	}
	cm.draining = true
	cm.drainDone = make(chan struct{})
	return true, cm.drainDone
}

// finishPendingDrainPass returns true when a concurrent wakeup requested
// another pass. Completion is published only after no coalesced wakeup remains.
func (cm *ConversationManager) finishPendingDrainPass(done chan struct{}) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if cm.drainRequested {
		cm.drainRequested = false
		return true
	}
	cm.draining = false
	cm.drainDone = nil
	close(done)
	return false
}

// takeProfileEdits brings the conversation up to its profile's settings, if
// it hasn't edited them, before a turn starts: a message or the queue's. It
// returns the service and model it followed to, or nil. It must precede the
// lifecycle lock, which applying settings takes.
func (cm *ConversationManager) takeProfileEdits(ctx context.Context) (llm.Service, string, error) {
	svc, model, err := cm.server.followProfile(ctx, cm)
	if err != nil {
		return svc, model, err
	}
	cm.mu.Lock()
	role, running := cm.role, cm.agentWorking
	opts := cm.conversationOptions
	old := cm.turnExecutableTools
	hasLoop := cm.loop != nil
	cm.mu.Unlock()
	if (role != roleTopLevel && role != roleSubagent) || running || !hasLoop {
		return svc, model, nil
	}
	tools, err := cm.server.profileExecutableTools(ctx, role.executableProfile(opts))
	if err != nil {
		return nil, "", err
	}
	tools = permittedExecutableTools(tools, opts)
	if !reflect.DeepEqual(old, tools) {
		err = cm.resetLoopAfter(true, func() error {
			if cm.IsAgentWorking() {
				return errAgentWorking
			}
			return nil
		})
		if errors.Is(err, errAgentWorking) {
			err = nil
		}
	}
	return svc, model, err
}

// drainPendingMessagesOwned performs one drain pass. The caller owns draining.
func (cm *ConversationManager) drainPendingMessagesOwned() {
	ctx := context.Background()
	// Only a turn takes profile edits, so an idle conversation keeps its
	// settings: follow only for a message to feed. feedQueued reads the
	// model the conversation follows to. Whatever is queued from here on
	// wakes a drain, which follows then.
	queued, err := cm.feedableQueue(ctx)
	if err != nil {
		cm.logger.Error("Failed to read queued messages", "error", err)
		return
	}
	if len(queued) == 0 {
		return
	}
	if _, _, err := cm.takeProfileEdits(ctx); err != nil {
		cm.logger.Error("Failed to follow profile", "error", err)
	}

	// Feeding a message is a lifecycle publication: cancellation/reset must not
	// clear or replace the target loop between the DB insert and QueueMessages.
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()

	for {
		// Never feed the loop while ApplySettings holds the queue; it drains
		// again when it is done.
		cm.mu.Lock()
		held := cm.changingSettings || cm.agentWorking
		cm.mu.Unlock()
		if held {
			return
		}
		queued, err = cm.feedableQueue(ctx)
		if err != nil {
			cm.logger.Error("Failed to read queued messages", "error", err)
			return
		}
		queued, err = cm.filterAutomaticWakeups(ctx, queued)
		if err != nil {
			cm.logger.Error("Failed to filter automatic wakeups", "error", err)
			return
		}
		if len(queued) == 0 {
			return
		}
		// Recording a message marks the agent working, and the turn it starts
		// drains whatever remains when it ends, including an item that failed
		// to record here. Without a recorded message, the next queued message
		// drains again. Retrying immediately would hot-spin on a persistent
		// failure such as a DB outage.
		if err := cm.feedQueued(ctx, queued); err != nil {
			cm.logger.Error("Failed to drain queued messages", "error", err)
			if !errors.Is(err, errActionRunning) {
				cm.markUndrainable(ctx)
				go cm.server.settleTurnEnds(cm.conversationID)
			}
			return
		}
	}
}

// feedableQueue returns the queued items that can be fed now. A
// transcription that is not ready yet blocks everything behind it, preserving
// FIFO order.
func (cm *ConversationManager) feedableQueue(ctx context.Context) ([]db.QueuedMessage, error) {
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(queued, func(qm db.QueuedMessage) bool {
		return qm.Kind == db.QueuedMessageKindTranscription && qm.State != db.QueuedMessageStateReady
	}); i >= 0 {
		queued = queued[:i]
	}
	return queued, nil
}

// markUndrainable records that nothing will drain the queue, so a turn end
// that waits on it is announced.
func (cm *ConversationManager) markUndrainable(ctx context.Context) {
	queued, err := cm.db.GetQueuedMessages(ctx, cm.conversationID)
	if err != nil || len(queued) == 0 {
		return
	}
	cm.mu.Lock()
	cm.undrainable = queued[0].ID
	cm.mu.Unlock()
}

// loopWillRunTurn reports whether the loop has a turn to run after the
// current one.
func (cm *ConversationManager) loopWillRunTurn() bool {
	cm.mu.Lock()
	l := cm.loop
	cm.mu.Unlock()
	return l != nil && l.WillRunTurn()
}

func (cm *ConversationManager) undrainableID() string {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.undrainable
}

// feedQueued records queued items in order and feeds them to the loop,
// starting one from the DB if none is running. It stops at the first item that
// fails so later items never overtake it. The caller holds loopLifecycleMu.
func (cm *ConversationManager) feedQueued(ctx context.Context, queued []db.QueuedMessage) error {
	if err := cm.checkProjectTurn(ctx); err != nil {
		return err
	}
	cm.mu.Lock()
	loopInstance := cm.loop
	warmModelID := cm.modelID
	warmIdleSaved := loopInstance != nil && !cm.agentWorking && cm.loopSourceID != ""
	cm.mu.Unlock()

	cm.logger.Info("Draining queued messages", "count", len(queued))
	if warmIdleSaved && warmModelID != "" {
		// A warm idle loop bypasses the cold-start path, but a saved route may
		// have had its key rotated or been deleted since the loop was built.
		// Reconcile before anything is recorded or dequeued: a rotated route
		// gets a fresh loop; a deleted one fails here and leaves the queue
		// intact. A running turn is never interrupted, and routes without a
		// saved source keep their existing behavior.
		svc, err := cm.server.llmManager.GetService(warmModelID)
		if err != nil {
			return fmt.Errorf("failed to get LLM service %q: %w", warmModelID, err)
		}
		if err := cm.ensureLoopLocked(svc, warmModelID); err != nil {
			return fmt.Errorf("failed to refresh loop: %w", err)
		}
		cm.mu.Lock()
		loopInstance = cm.loop
		cm.mu.Unlock()
		if loopInstance == nil {
			return errors.New("conversation loop not initialized")
		}
	}
	if loopInstance == nil {
		// Hydrate before reading the model: a stopped loop forgets it, and
		// messages queued by subagents and background jobs carry none.
		// Queued messages have no messages rows until they are recorded
		// below, so hydrating history cannot load them twice.
		if err := cm.Hydrate(ctx); err != nil {
			return fmt.Errorf("failed to hydrate: %w", err)
		}
		// The conversation's model wins: a settings change may have
		// replaced the one the messages were queued with.
		modelID := cm.GetModel()
		if i := slices.IndexFunc(queued, func(qm db.QueuedMessage) bool { return qm.Model != "" }); modelID == "" && i >= 0 {
			modelID = queued[i].Model
		}
		svc, err := cm.server.llmManager.GetService(modelID)
		if err != nil {
			return fmt.Errorf("failed to get LLM service %q: %w", modelID, err)
		}
		if err := cm.ensureLoopLocked(svc, modelID); err != nil {
			return fmt.Errorf("failed to start loop: %w", err)
		}
		cm.mu.Lock()
		loopInstance = cm.loop
		cm.hasConversationEvents = true
		cm.mu.Unlock()
	}

	// Hand the loop every recorded message at once, so its next request
	// includes them all rather than starting on the first.
	var messages []llm.Message
	var runner loop.TurnRunner
	var firstSeq int64
	var typed bool
	defer func() {
		if runner != nil {
			loopInstance.QueueTurn(messages[0], runner)
		} else {
			loopInstance.QueueMessages(messages...)
		}
		if typed {
			cm.scheduleChapterIndex(firstSeq - 1)
		}
	}()
	for _, qm := range queued {
		var raw llm.Message
		if err := json.Unmarshal(qm.Llm, &raw); err != nil {
			return err
		}
		run, err := cm.prepareProfileTurn(ctx, raw, qm.UserData)
		if err != nil {
			warning := fmt.Sprintf("Queued message could not start: %v. Fix its profile or cancel the queued message to continue.", err)
			return errors.Join(err, cm.recordWarning(ctx, warning))
		}
		if len(messages) > 0 && run != nil {
			break
		}
		user, message, seq, err := cm.recordQueued(ctx, qm)
		if errors.Is(err, db.ErrQueuedMessageNotFound) {
			cm.logger.Info("Skipping cancelled queued message", "queued_id", qm.ID)
			continue
		}
		if err != nil {
			return err
		}
		if len(messages) == 0 {
			firstSeq = seq
		}
		typed = typed || typedUserForLLM(user, qm.UserData)
		if qm.Kind == db.QueuedMessageKindTranscription {
			cm.server.generateSlugAsync(cm.conversationID, messageText(user), qm.Model)
		}
		// notifySubscribers (fired by the record) already carried the cleaned
		// array, so the ghost clears live.
		messages = append(messages, message)
		cm.mu.Lock()
		cm.profileTurn = run != nil
		cm.mu.Unlock()
		if run != nil {
			runner = run
			break
		}
	}
	return nil
}

const maxConsecutiveWarnings = 3

func (cm *ConversationManager) recordRoutingWarning(ctx context.Context, notice loop.RoutingNotice) error {
	message, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID:      cm.conversationID,
		Type:                db.MessageTypeWarning,
		UserData:            map[string]any{"text": notice.Text(), "routing": notice},
		ExcludedFromContext: true,
		BumpTimestamp:       true,
	})
	if err != nil {
		return err
	}
	cm.Touch()
	return cm.publishCreated(ctx, *message)
}

func (cm *ConversationManager) recordWarning(ctx context.Context, text string) error {
	result, err := cm.db.CreateWarningMessage(ctx, cm.conversationID, text, maxConsecutiveWarnings, "Suppressing further warnings.")
	if err != nil {
		return err
	}
	cm.Touch()
	if result.Suppressed {
		return nil
	}
	// publishStream, not subpub.Publish: warnings carry a real sequence_id, so
	// reaching only the per-conversation subpub (legacy
	// /api/conversation/<id>/stream) would hide them from the web UI, which
	// listens on /api/stream2 (streamPub). That is not just a display bug: the
	// client would see seq N missing while N+1 arrives, and its message cache
	// correctly treats that skip as a hole and discards its cached history. Since
	// warnings fire on ordinary LLM retries, that would force full conversation
	// re-downloads on any flaky-LLM day.
	cm.publishStream(result.Message.SequenceID, StreamResponse{
		Messages:     toAPIMessages([]generated.Message{*result.Message}),
		Conversation: &result.Conversation,
	})
	return nil
}

// Touch updates last activity timestamp.
func (cm *ConversationManager) Touch() {
	cm.mu.Lock()
	cm.lastActivity = time.Now()
	cm.mu.Unlock()
}

func hasSystemMessage(messages []generated.Message) bool {
	for _, msg := range messages {
		if msg.Type == string(db.MessageTypeSystem) {
			return true
		}
	}
	return false
}

func hasNonSystemMessages(messages []generated.Message) bool {
	for _, msg := range messages {
		if msg.Type == string(db.MessageTypeUser) || msg.Type == string(db.MessageTypeAgent) {
			return true
		}
	}
	return false
}

func (cm *ConversationManager) recreateBtwReaderSystemPrompt(ctx context.Context) (*generated.Message, error) {
	messages, err := cm.db.ListMessages(ctx, cm.conversationID)
	if err != nil {
		return nil, fmt.Errorf("failed to load prior BTW reader system prompt: %w", err)
	}

	systemMessage := llm.UserStringMessage(btwReaderRestrictionPrompt + "\n")
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Type != string(db.MessageTypeSystem) {
			continue
		}
		systemMessage, err = convertToLLMMessage(messages[i])
		if err != nil {
			return nil, fmt.Errorf("failed to decode prior BTW reader system prompt: %w", err)
		}
		break
	}

	created, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: cm.conversationID,
		Type:           db.MessageTypeSystem,
		LLMData:        systemMessage,
		UsageData:      llm.Usage{},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to recreate BTW reader system prompt: %w", err)
	}
	return created, nil
}

// promptIntegrations lists, for the system prompt, the registered MCP servers
// with the attached MCP integrations, the attached exe-dev integrations, and
// what the attached integrations let the agent do.
// Failures are logged: the prompt goes on without what failed.
func (cm *ConversationManager) promptIntegrations(ctx context.Context) ([]MCPServerInfo, []ExeDevIntegrationInfo, IntegrationCapabilities) {
	env, integrations, err := cm.listIntegrations(ctx)
	if err != nil {
		cm.logger.Warn("failed to list integrations for system prompt", "error", err)
	}
	servers, err := cm.mcpServerInfos(ctx, mcpIntegrationsOf(env, integrations))
	if err != nil {
		cm.logger.Warn("failed to list MCP servers for system prompt", "error", err)
	}
	return servers, exeDevIntegrationsOf(env, integrations), integrationCapabilitiesOf(env, integrations)
}

// mcpServerInfos lists the registered MCP servers and the attached MCP
// integrations for the system prompt.
func (cm *ConversationManager) mcpServerInfos(ctx context.Context, integrations []mcpServerJSON) ([]MCPServerInfo, error) {
	var rows []generated.McpServer
	err := cm.db.Queries(ctx, func(q *generated.Queries) (err error) {
		rows, err = q.ListMCPServers(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	all := make([]mcpServerJSON, len(rows))
	for i, row := range rows {
		all[i].Server = mcp.Server{Name: row.Name, URL: row.Url, Description: row.Description}
	}
	all = mergeMCPIntegrations(all, integrations)
	servers := make([]MCPServerInfo, len(all))
	for i, srv := range all {
		servers[i] = MCPServerInfo{Name: srv.Name, Description: srv.Description}
	}
	return servers, nil
}

func (cm *ConversationManager) createSystemPrompt(ctx context.Context) (*generated.Message, error) {
	cm.mu.Lock()
	opts := cm.conversationOptions
	cm.mu.Unlock()
	prompt, err := cm.renderSystemPrompt(ctx, opts)
	if err != nil {
		return nil, err
	}
	return cm.storeSystemPrompt(ctx, prompt)
}

// storedInitialWorkingDir reads the first system prompt in the generation.
func storedInitialWorkingDir(messages []generated.Message, localTopLevel bool) string {
	for _, row := range messages {
		if row.Type != string(db.MessageTypeSystem) {
			continue
		}
		var data struct {
			InitialDir *string `json:"initial_dir"`
		}
		if row.UserData != nil && json.Unmarshal([]byte(*row.UserData), &data) == nil && data.InitialDir != nil {
			return *data.InitialDir
		}
		if localTopLevel {
			// Older built-in prompts named the path in their opening lines.
			msg, err := convertToLLMMessage(row)
			if err == nil {
				const header = "You are Shelley, a coding agent. Communicate with brevity. Be persistent and creative.\n\nInitial pwd: "
				if text, ok := strings.CutPrefix(messageText(msg), header); ok {
					dir, _, _ := strings.Cut(text, "\n")
					if filepath.IsAbs(dir) {
						return dir
					}
				}
			}
		}
		break
	}
	return ""
}

// renderedSystemPrompt is a system prompt ready to store.
type renderedSystemPrompt struct {
	text       string
	display    map[string]any
	initialDir string
}

// renderSystemPrompt renders the system prompt the conversation would have
// with opts, without storing it.
func (cm *ConversationManager) renderSystemPrompt(ctx context.Context, opts db.ConversationOptions) (renderedSystemPrompt, error) {
	cm.mu.Lock()
	initialDir := cm.initialWorkingDir
	cm.mu.Unlock()
	discoveryDir := cm.HostDir()
	if cm.role != roleTopLevel {
		return cm.renderSubagentSystemPrompt(ctx, opts, discoveryDir, initialDir)
	}
	promptOpts := []SystemPromptOption{func(d *SystemPromptData) {
		d.InitialWorkingDirectory = initialDir
	}}
	if cm.userEmail != "" {
		promptOpts = append(promptOpts, WithUserEmail(cm.userEmail))
	}
	servers, exeDev, capabilities := cm.promptIntegrations(ctx)
	promptOpts = append(promptOpts, WithMCPServers(servers), WithExeDevIntegrations(exeDev), WithIntegrationCapabilities(capabilities), WithTemplate(opts.SystemPrompt), WithProfile(opts.Profile))
	text, promptSkills, err := generateSystemPromptWithIntegrationSkills(discoveryDir, cm.integrationSkills.Skills(ctx), promptOpts...)
	if err != nil {
		return renderedSystemPrompt{}, fmt.Errorf("failed to generate system prompt: %w", err)
	}
	display, err := cm.systemPromptDisplayData(ctx, opts, promptSkills)
	if err != nil {
		return renderedSystemPrompt{}, err
	}
	return renderedSystemPrompt{text: text, display: display, initialDir: initialDir}, nil
}

// storeSystemPrompt stores prompt as the conversation's system message. It
// stores nothing, and returns nil, for an empty prompt.
func (cm *ConversationManager) storeSystemPrompt(ctx context.Context, prompt renderedSystemPrompt) (*generated.Message, error) {
	if prompt.text == "" {
		cm.logger.Info("Skipping empty system prompt generation")
		return nil, nil
	}
	created, err := cm.db.CreateMessage(ctx, cm.systemPromptParams(prompt))
	if err != nil {
		return nil, fmt.Errorf("failed to store system prompt: %w", err)
	}

	// Intentionally do NOT bump conversation updated_at here: system prompt
	// generation is internal metadata triggered lazily by Hydrate, and bumping
	// the timestamp would reorder the conversation list every time a stream
	// connects to a brand-new conversation.

	cm.logger.Info("Stored system prompt", "length", len(prompt.text))
	return created, nil
}

func (cm *ConversationManager) systemPromptParams(prompt renderedSystemPrompt) db.CreateMessageParams {
	return db.CreateMessageParams{
		ConversationID: cm.conversationID,
		Type:           db.MessageTypeSystem,
		LLMData: llm.Message{
			Role:    llm.MessageRoleUser,
			Content: []llm.Content{{Type: llm.ContentTypeText, Text: prompt.text}},
		},
		UserData:    systemPromptUserData{InitialDir: prompt.initialDir, ShelleyBuild: cm.server.buildOrEmpty()},
		UsageData:   llm.Usage{},
		DisplayData: prompt.display,
	}
}

type promptToolDesc struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	SourcePath  string          `json:"source_path,omitempty"`
	Origin      string          `json:"origin"`
	Type        string          `json:"type,omitempty"`
	ServerSide  bool            `json:"server_side,omitempty"`
}

func executablePromptTool(tool *llm.Tool) promptToolDesc {
	return promptToolDesc{Name: tool.Name, Description: tool.Description, Parameters: tool.InputSchema, Origin: "Executable"}
}

// systemPromptDisplayData builds the tool and skill metadata shown alongside a
// persisted system prompt. Skill bodies stay out of display data; the card only
// needs discovery metadata and the activation command.
func systemPromptDisplayData(cfg claudetool.ToolSetConfig, promptSkills []skills.Skill, executables ...*llm.Tool) map[string]any {
	type skillDesc struct {
		SkillCatalogEntry
		License       string            `json:"license,omitempty"`
		Compatibility string            `json:"compatibility,omitempty"`
		When          string            `json:"when,omitempty"`
		AllowedTools  string            `json:"allowed_tools,omitempty"`
		Metadata      map[string]string `json:"metadata,omitempty"`
	}

	ts := claudetool.NewToolSet(context.Background(), cfg)
	defer ts.Cleanup()

	toolDescs := make([]promptToolDesc, 0, len(ts.Tools()))
	for _, tool := range ts.Tools() {
		var params json.RawMessage
		if len(tool.InputSchema) > 0 && string(tool.InputSchema) != "null" {
			params = tool.InputSchema
		}
		origin := "Shelley"
		sourcePath := ""
		if tool.ServerSide {
			origin = "Provider"
		} else if info, ok := claudetool.ToolInfoByName(tool.Name); ok {
			sourcePath = info.SourcePath
		}
		toolDescs = append(toolDescs, promptToolDesc{
			Name:        tool.Name,
			Description: tool.Description,
			Parameters:  params,
			SourcePath:  sourcePath,
			Origin:      origin,
			Type:        tool.Type,
			ServerSide:  tool.ServerSide,
		})
	}
	for _, tool := range executables {
		toolDescs = append(toolDescs, executablePromptTool(tool))
	}

	skillDescs := make([]skillDesc, 0, len(promptSkills))
	for _, skill := range promptSkills {
		skillDescs = append(skillDescs, skillDesc{
			SkillCatalogEntry: skillCatalogEntry(skill),
			License:           skill.License,
			Compatibility:     skill.Compatibility,
			When:              skill.When,
			AllowedTools:      skill.AllowedTools,
			Metadata:          skill.Metadata,
		})
	}

	return map[string]any{
		"tools":  toolDescs,
		"skills": skillDescs,
	}
}

// Refresh just the executable metadata. Grant edits don't change prompt text,
// skills, or built-in tools.
func (cm *ConversationManager) refreshPromptExecutables(ctx context.Context, rows []generated.Message, executables []*llm.Tool) error {
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.Type != string(db.MessageTypeSystem) {
			continue
		}
		display := make(map[string]json.RawMessage)
		if row.DisplayData != nil {
			if err := json.Unmarshal([]byte(*row.DisplayData), &display); err != nil {
				return err
			}
		}
		var tools []promptToolDesc
		if raw, ok := display["tools"]; ok {
			if err := json.Unmarshal(raw, &tools); err != nil {
				return err
			}
		}
		next := slices.DeleteFunc(slices.Clone(tools), func(tool promptToolDesc) bool { return tool.Origin == "Executable" })
		for _, tool := range executables {
			next = append(next, executablePromptTool(tool))
		}
		if reflect.DeepEqual(next, tools) {
			return nil
		}
		if display == nil {
			display = make(map[string]json.RawMessage)
		}
		if next == nil {
			next = []promptToolDesc{}
		}
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		display["tools"] = data
		var userData json.RawMessage
		if row.UserData != nil {
			userData = json.RawMessage(*row.UserData)
		}
		msg, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
			ConversationID: cm.conversationID,
			Type:           db.MessageTypeSystem,
			LLMData:        json.RawMessage(derefString(row.LlmData)),
			UserData:       userData,
			DisplayData:    display,
		})
		if err != nil {
			return err
		}
		return cm.publishCreated(ctx, *msg)
	}
	return nil
}

func (cm *ConversationManager) systemPromptDisplayData(ctx context.Context, opts db.ConversationOptions, promptSkills []skills.Skill) (map[string]any, error) {
	cfg := cm.toolSetConfig
	applyToolOptions(&cfg, opts)
	cfg.InPlaceCompactor = inPlaceCompactor{cm: cm}
	cfg.UserMessageFinder = cm.userMessageFinder()

	cfg.UserChat, cfg.Slack = cm.chats(opts)
	var executables []*llm.Tool
	if profile := cm.role.executableProfile(opts); profile != "" && cm.server != nil {
		defs, err := cm.server.profileExecutableTools(ctx, profile)
		if err != nil {
			return nil, err
		}
		executables, err = claudetool.NewExecutableTools(permittedExecutableTools(defs, opts), cm.HostDir)
		if err != nil {
			return nil, err
		}
	}
	return systemPromptDisplayData(cfg, promptSkills, executables...), nil
}

// renderSubagentSystemPrompt is renderSystemPrompt for subagents and
// internal workers.
func (cm *ConversationManager) renderSubagentSystemPrompt(ctx context.Context, opts db.ConversationOptions, discoveryDir, initialDir string) (renderedSystemPrompt, error) {
	// Only subagents use MCP tools and exe-dev integrations; internal
	// workers (transcriptions) don't, and notifyMCPServersChanged skips them
	// too.
	var mcpServers []MCPServerInfo
	var exeDev []ExeDevIntegrationInfo
	if cm.role == roleSubagent {
		mcpServers, exeDev, _ = cm.promptIntegrations(ctx)
	}
	text, promptSkills, err := generateSubagentSystemPromptWithIntegrationSkills(discoveryDir, cm.role == roleSubagent, cm.integrationSkills.Skills(ctx), mcpServers, exeDev, cmp.Or(opts.SubagentProfile, opts.Profile), &initialDir)
	if err != nil {
		return renderedSystemPrompt{}, fmt.Errorf("failed to generate subagent system prompt: %w", err)
	}
	if opts.SubagentProfile != "" && opts.SystemPrompt != "" {
		data, err := collectSystemData(discoveryDir, cm.integrationSkills.Skills(ctx),
			WithTemplate(opts.SystemPrompt), WithProfile(opts.SubagentProfile),
			WithUserEmail(cm.userEmail), WithMCPServers(mcpServers), WithExeDevIntegrations(exeDev),
			func(d *SystemPromptData) { d.InitialWorkingDirectory = initialDir })
		if err != nil {
			return renderedSystemPrompt{}, fmt.Errorf("failed to collect profile prompt data: %w", err)
		}
		profilePrompt, err := renderSystemPrompt(data)
		if err != nil {
			return renderedSystemPrompt{}, fmt.Errorf("failed to render profile prompt: %w", err)
		}
		text += "\n\n" + profilePrompt
	}
	display, err := cm.systemPromptDisplayData(ctx, opts, promptSkills)
	if err != nil {
		return renderedSystemPrompt{}, err
	}
	return renderedSystemPrompt{text: text, display: display, initialDir: initialDir}, nil
}

func subagentPromptCacheKey(system []llm.SystemContent, modelID string) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00", modelID)
	for _, item := range system {
		fmt.Fprintf(hash, "%s\x00%s\x00", item.Type, item.Text)
	}
	return fmt.Sprintf("subagent-%x", hash.Sum(nil)[:16])
}

func (cm *ConversationManager) partitionMessages(messages []generated.Message) ([]llm.Message, []llm.SystemContent, error) {
	items, system, err := cm.contextItems(messages)
	if err != nil {
		return nil, nil, err
	}
	history := make([]llm.Message, len(items))
	for i, it := range items {
		history[i] = it.message
	}
	return history, system, nil
}

// contextItems builds the LLM's view of messages (one generation's context
// rows, in sequence order): the system prompt, and the compacted history with
// distillation overrides and sender provenance applied to user messages.
func (cm *ConversationManager) contextItems(messages []generated.Message) ([]contextItem, []llm.SystemContent, error) {
	history, systemMessages, err := compactedContext(cm.logger, messages)
	if err != nil {
		return nil, nil, err
	}
	var system []llm.SystemContent
	for _, m := range systemMessages {
		for _, content := range m.Content {
			if content.Type == llm.ContentTypeText && content.Text != "" {
				system = append(system, llm.SystemContent{Type: "text", Text: content.Text})
			}
		}
	}
	showSequenceIDs := cm.showsSequenceIDs()
	for i := range history {
		src := history[i].source
		if src == nil || src.Type != string(db.MessageTypeUser) {
			continue
		}
		cm.applyDistillationContentOverride(&history[i].message, *src)
		var userData []byte
		if src.UserData != nil {
			userData = []byte(*src.UserData)
		}
		wrapped, err := messageWithSenderProvenance(history[i].message, userData)
		if err != nil {
			return nil, nil, fmt.Errorf("apply sender provenance to message %s: %w", src.MessageID, err)
		}
		if showSequenceIDs && typedUserForLLM(history[i].message, userData) {
			origin, err := originSequenceID(*src)
			if err != nil {
				return nil, nil, fmt.Errorf("origin sequence of message %s: %w", src.MessageID, err)
			}
			wrapped, err = messageWithSequenceID(wrapped, derefString(src.ExternalMessageID), origin)
			if err != nil {
				return nil, nil, fmt.Errorf("render user message %s: %w", src.MessageID, err)
			}
		}
		history[i].message = wrapped
	}
	return history, system, nil
}

func (cm *ConversationManager) applyDistillationContentOverride(llmMsg *llm.Message, msg generated.Message) {
	content, ok := resolveDistilledContent(msg)
	if !ok {
		return
	}
	for i := range llmMsg.Content {
		if llmMsg.Content[i].Type == llm.ContentTypeText {
			llmMsg.Content[i].Text = content
			return
		}
	}
	llmMsg.Content = append(llmMsg.Content, llm.Content{Type: llm.ContentTypeText, Text: content})
}

func (cm *ConversationManager) logSystemPromptState(system []llm.SystemContent, messageCount int) {
	if len(system) == 0 {
		cm.logger.Warn("No system prompt found in database", "message_count", messageCount)
		return
	}

	length := 0
	for _, sys := range system {
		length += len(sys.Text)
	}
	cm.logger.Info("Loaded system prompt from database", "system_items", len(system), "total_length", length)
}

func (cm *ConversationManager) waitForLoopTeardownLocked() {
	for {
		cm.mu.Lock()
		tearingDown := cm.loopTearingDown
		done := cm.loopLifecycleDone
		cm.mu.Unlock()
		if !tearingDown {
			return
		}

		// The loop being torn down can need cm.mu while it exits. Do not hold
		// the lifecycle mutex while waiting, or cancellation/reset would turn
		// that ordinary exit into a lock inversion.
		cm.loopLifecycleMu.Unlock()
		<-done
		cm.loopLifecycleMu.Lock()
	}
}

func (cm *ConversationManager) isCurrentLoopGeneration(generation uint64) bool {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return !cm.loopTearingDown && cm.loop != nil && cm.loopGeneration == generation
}

// finishLoopTeardownLocked reopens the lifecycle boundary after its owner has
// cancelled/waited/recorded all required teardown state. expectedGeneration is
// captured before the owner releases loopLifecycleMu; checking it on return
// makes a stale teardown unable to reopen a newer lifecycle. The caller must
// hold loopLifecycleMu.
func (cm *ConversationManager) finishLoopTeardownLocked(expectedGeneration uint64) {
	cm.mu.Lock()
	if !cm.loopTearingDown || cm.loopGeneration != expectedGeneration {
		cm.mu.Unlock()
		return
	}
	done := cm.loopLifecycleDone
	cm.loopTearingDown = false
	cm.loopLifecycleDone = nil
	cm.cancelling = false
	cm.mu.Unlock()
	close(done)
}

// detachedLoop is a loop removed from the manager while its teardown boundary
// is still open.
type detachedLoop struct {
	cancel     context.CancelFunc
	done       <-chan struct{}
	toolSet    *claudetool.ToolSet
	generation uint64
}

// detachLoopLocked uninstalls the current loop and opens a teardown boundary:
// advancing the generation invalidates the loop's delayed callbacks, and
// loopTearingDown blocks any replacement until finishLoopTeardownLocked closes
// the boundary with the returned generation. The caller holds loopLifecycleMu
// and cm.mu.
func (cm *ConversationManager) detachLoopLocked() detachedLoop {
	cm.loopGeneration++
	detached := detachedLoop{
		cancel:     cm.loopCancel,
		done:       cm.loopDone,
		toolSet:    cm.toolSet,
		generation: cm.loopGeneration,
	}
	cm.loopTearingDown = true
	cm.loopLifecycleDone = make(chan struct{})
	cm.loopCancel = nil
	cm.loopCtx = nil
	cm.loopDone = nil
	cm.loop = nil
	cm.modelID = ""
	cm.loopSourceID = ""
	cm.loopSourceRevision = 0
	cm.toolSet = nil
	cm.profileTurn = false
	return detached
}

// stop cancels a detached loop, waits for it to exit unless done is nil, and
// releases its tools. A waiting caller must not hold cm.mu or loopLifecycleMu:
// the exiting loop may need them.
func (d detachedLoop) stop() {
	if d.cancel != nil {
		d.cancel()
	}
	if d.done != nil {
		<-d.done
	}
	if d.toolSet != nil {
		d.toolSet.Cleanup()
	}
}

// ensureLoop creates a loop only after any prior lifecycle transition has
// completed. Callers that already hold loopLifecycleMu use ensureLoopLocked.
func (cm *ConversationManager) ensureLoop(service llm.Service, modelID string) error {
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	cm.waitForLoopTeardownLocked()
	return cm.ensureLoopLocked(service, modelID)
}

func (cm *ConversationManager) serviceForLoop(service llm.Service) (llm.Service, error) {
	if cm.decorateService == nil {
		return service, nil
	}
	return cm.decorateService(service)
}

func (cm *ConversationManager) ensureLoopLocked(service llm.Service, modelID string) error {
	var err error
	sourceID, sourceRevision := "", uint64(0)
	if cm.resolveModelService != nil {
		current, currentSource, revision, err := cm.resolveModelService(modelID)
		if err != nil {
			return err
		}
		service, sourceID, sourceRevision = current, currentSource, revision
	}
	cm.mu.Lock()
	// cm.modelID is the conversation's model once hydrated, even without a
	// loop: a caller that resolved its model before a settings change must
	// not build the loop on the old one.
	if existingModel := cm.modelID; existingModel != "" && modelID != "" && existingModel != modelID {
		cm.mu.Unlock()
		return fmt.Errorf("%w: conversation already uses model %s; requested %s", errConversationModelMismatch, existingModel, modelID)
	}
	if cm.loop != nil {
		if !cm.agentWorking && cm.loopSourceID != "" &&
			(cm.loopSourceID != sourceID || cm.loopSourceRevision != sourceRevision) {
			// Same-model refresh: the conversation's account must survive a
			// failed rebuild, or queued work and retries would fall back to
			// the host default.
			conversationModel := cm.modelID
			detached := cm.detachLoopLocked()
			cm.modelID = conversationModel
			cm.mu.Unlock()
			cm.loopLifecycleMu.Unlock()
			detached.stop()
			cm.loopLifecycleMu.Lock()
			cm.finishLoopTeardownLocked(detached.generation)
			return cm.ensureLoopLocked(service, modelID)
		}
		cm.mu.Unlock()
		return nil
	}

	// loopLifecycleMu is held, so this value remains reserved until we publish
	// the new loop below. Capturing it in callbacks lets them reject events from
	// this loop after a later cancellation or reset advances the generation.
	generation := cm.loopGeneration + 1
	recordMessage := cm.recordMessage
	logger := cm.logger
	cwd := cm.cwd
	toolSetConfig := cm.toolSetConfig
	conversationID := cm.conversationID
	conversationOpts := cm.conversationOptions
	role := cm.role
	chatMode := messageUserOn(role, conversationOpts)
	database := cm.db
	toolSetConfig.Env = claudetool.ShelleyEnv{
		ConversationSlug: cm.slug,
		Model:            modelID,
		UserEmail:        cm.userEmail,
		Port:             cm.serverPort,
		Socket:           cm.serverSocket,
	}
	cm.mu.Unlock()

	var executableTools []claudetool.ExecutableTool
	executableProfile := role.executableProfile(conversationOpts)
	if executableProfile != "" && cm.server != nil {
		executableTools, err = cm.server.profileExecutableTools(context.Background(), executableProfile)
		if err != nil {
			return err
		}
		executableTools = permittedExecutableTools(executableTools, conversationOpts)
	}

	// Load conversation history fresh from the database. This is the canonical
	// read — Hydrate only handles metadata and system prompt generation.
	// Reading here ensures we always see messages added asynchronously
	// (e.g. in-place compactions).
	var dbMessages []generated.Message
	err = database.Queries(context.Background(), func(q *generated.Queries) error {
		var err error
		dbMessages, err = q.ListMessagesForContext(context.Background(), conversationID)
		return err
	})
	if err != nil {
		return fmt.Errorf("failed to load conversation history: %w", err)
	}
	history, system, err := cm.partitionMessages(dbMessages)
	if err != nil {
		return fmt.Errorf("failed to prepare conversation history: %w", err)
	}
	if cm.server != nil && (role == roleTopLevel || role == roleSubagent) {
		tools, err := claudetool.NewExecutableTools(executableTools, cm.HostDir)
		if err != nil {
			return err
		}
		if err := cm.refreshPromptExecutables(context.Background(), dbMessages, tools); err != nil {
			return fmt.Errorf("failed to refresh system prompt executables: %w", err)
		}
	}
	cm.logSystemPromptState(system, len(dbMessages))

	// Create tools for this conversation with the conversation's working directory
	toolSetConfig.WorkingDir = cwd
	toolSetConfig.ModelID = modelID
	toolSetConfig.ConversationID = conversationID
	toolSetConfig.ParentConversationID = conversationID // For subagent tool
	toolSetConfig.UserWaiting = cm.userMessageWaiting
	toolSetConfig.OnCheckoutEdit = cm.noteCheckoutEdit
	toolSetConfig.OnWorkingDirChange = func(newDir string) {
		// Persist working directory change to database
		if err := database.UpdateConversationCwd(context.Background(), conversationID, newDir); err != nil {
			logger.Error("failed to persist working directory change", "error", err, "newDir", newDir)
			return
		}

		// Update local cwd
		cm.mu.Lock()
		cm.cwd = newDir
		if cm.toolSet != nil {
			cm.toolSet.WorkingDir().Set(newDir)
		}
		cm.mu.Unlock()

		if cm.server != nil && cm.server.chatSpecificGraphsEnabled.Load() {
			cm.noteCheckoutEdit(context.Background(), toolSetConfig.VM, newDir)
		}

		// Broadcast conversation update to subscribers so UI gets the new cwd
		var conv generated.Conversation
		err := database.Queries(context.Background(), func(q *generated.Queries) error {
			var err error
			conv, err = q.GetConversation(context.Background(), conversationID)
			return err
		})
		if err != nil {
			logger.Error("failed to get conversation for cwd broadcast", "error", err)
			return
		}
		cm.broadcastStream(StreamResponse{
			Conversation: &conv,
		})
		// The list patch stream refreshes from the Pool commit hook.
	}

	// Create a context with the conversation ID for LLM request recording/prefix dedup
	baseCtx := llmhttp.WithConversationID(context.Background(), conversationID)
	processCtx, cancel := context.WithTimeout(baseCtx, 12*time.Hour)

	applyToolOptions(&toolSetConfig, conversationOpts)
	toolSetConfig.ReasoningLevel = conversationOpts.ThinkingLevel
	if role == roleBtwReader {
		toolSetConfig.EnableJITInstall = false
		toolSetConfig.EnableBrowser = true
		toolSetConfig.DisableAllTools = true
		toolSetConfig.ToolOverrides = map[string]string{
			"bash":       "on",
			"read_image": "on",
		}
	}
	toolSetConfig.InPlaceCompactor = inPlaceCompactor{cm: cm, generation: generation}
	toolSetConfig.UserMessageFinder = cm.userMessageFinder()

	toolSetConfig.UserChat, toolSetConfig.Slack = cm.chats(conversationOpts)
	toolSet := claudetool.NewToolSet(processCtx, toolSetConfig)
	if err := toolSet.AddExecutableTools(executableTools, toolSetConfig.Secrets); err != nil {
		toolSet.Cleanup()
		cancel()
		return fmt.Errorf("profile executable tools: %w", err)
	}
	if cm.server != nil {
		cm.server.guardExecutableTools(toolSet.Tools(), executableProfile, executableTools)
	}
	var nudger *contextNudger
	if claudetool.IsToolEnabled(claudetool.CompactInPlaceName, toolSetConfig.ToolOverrides, toolSetConfig.DisableAllTools) &&
		!conversationOpts.DisableCompactNudges {
		// Settings markers are excluded from model context, but a threshold
		// change can leave a nudge pending.
		var markers []generated.Message
		markers, err = database.ListMessagesByType(processCtx, conversationID, db.MessageTypeModelChange)
		if err == nil {
			rows := slices.Clone(dbMessages)
			for _, marker := range markers {
				if len(dbMessages) > 0 && marker.Generation == dbMessages[len(dbMessages)-1].Generation {
					rows = append(rows, marker)
				}
			}
			slices.SortFunc(rows, func(a, b generated.Message) int {
				return cmp.Compare(a.SequenceID, b.SequenceID)
			})
			nudger, err = newContextNudger(conversationOpts.CompactNudgeTokens, rows)
		}
		if err != nil {
			cancel()
			toolSet.Cleanup()
			return err
		}
		record := recordMessage
		recordMessage = func(ctx context.Context, message llm.Message, messageID string, usage llm.Usage, otherUsage []llm.PurposedUsage) error {
			nudger.observe(usage)
			return record(ctx, message, messageID, usage, otherUsage)
		}
	}

	// streamFlusher batches LLM stream deltas and flushes them periodically
	// to avoid overwhelming the bounded subpub queue with hundreds
	// of individual deltas per second from the Anthropic SSE stream.
	sf := newStreamFlusher(cm, streamFlushInterval, func() bool {
		return cm.isCurrentLoopGeneration(generation)
	})

	service, err = cm.serviceForLoop(service)
	if err != nil {
		cancel()
		toolSet.Cleanup()
		return fmt.Errorf("decorate LLM service: %w", err)
	}
	promptCacheKey := ""
	if role == roleSubagent || role == roleWorker {
		promptCacheKey = subagentPromptCacheKey(system, modelID)
	}
	loopInstance := loop.NewLoop(loop.Config{
		LLM:            service,
		ModelID:        modelID,
		History:        history,
		Tools:          toolSet.Tools(),
		ToolsForTurn:   toolSet.ToolsForTurn,
		ThinkingLevel:  llm.ParseThinkingLevel(conversationOpts.ThinkingLevel),
		PromptCacheKey: promptCacheKey,
		RecordMessage: func(ctx context.Context, message llm.Message, messageID string, usage llm.Usage, otherUsage []llm.PurposedUsage) error {
			// Before recording: recording the turn's end schedules the
			// suggestion, which reads the tail.
			if !message.ExcludedFromContext && cm.isCurrentLoopGeneration(generation) {
				cm.mu.Lock()
				if cm.cacheWarmTail != nil {
					cm.cacheWarmTail = append(cm.cacheWarmTail, message)
				}
				cm.mu.Unlock()
			}
			return recordMessage(ctx, message, messageID, usage, otherUsage)
		},
		RecordWarning: func(ctx context.Context, text string) error {
			return cm.recordWarning(ctx, text)
		},
		RecordRoutingWarning: cm.recordRoutingWarning,
		Logger:               logger,
		System:               system,
		GitTracker:           toolSet.GitTracker(),
		OnGitStateChange: func(ctx context.Context, state *gitstate.GitState) {
			cm.recordGitStateChange(ctx, state)
		},
		OnGitCheckout: func(ctx context.Context, state *gitstate.GitState) {
			cm.recordCheckout(ctx, "", state.Worktree)
		},
		OnToolProgress: func(progress llm.ToolProgress) {
			if !cm.isCurrentLoopGeneration(generation) {
				return
			}
			cm.broadcastStream(StreamResponse{
				ToolProgress: &progress,
			})
		},
		OnStreamDelta: sf.Push,
		OnPublicProgress: func(progress llm.PublicProgress) {
			if cm.server != nil && cm.isCurrentLoopGeneration(generation) {
				cm.server.liveCalls.withActiveProgress(cm.conversationID, func(c *liveCall) { c.notePublicProgress(progress, chatMode) })
			}
		},
		OnStreamDone: sf.Flush,
		OnSuccessfulRequest: func(req *llm.Request) {
			if !cm.isCurrentLoopGeneration(generation) {
				return
			}
			warm := *req
			warm.OnStream, warm.OnPublicProgress, warm.OnRetry = nil, nil, nil
			cm.mu.Lock()
			cm.cacheWarmRequest, cm.cacheWarmService, cm.cacheWarmTail = &warm, service, []llm.Message{}
			cm.cacheWarmModelID, cm.cacheWarmRevision = modelID, sourceRevision
			cm.mu.Unlock()
		},
		InjectMessages: func(ctx context.Context) (loop.Injection, error) {
			return cm.takeInjectable(ctx, generation, nudger)
		},
		// A message can arrive too late to join the turn before, which
		// already marked the conversation idle. Otherwise whoever started
		// the turn marked it working, idle compaction included. The
		// lifecycle lock orders this with a settings change, which refuses
		// a working conversation and replaces the loop.
		OnTurnStart: func() {
			cm.loopLifecycleMu.Lock()
			defer cm.loopLifecycleMu.Unlock()
			if cm.isCurrentLoopGeneration(generation) && !cm.IsAgentWorking() {
				cm.SetAgentWorking(true)
			}
		},
	})

	cm.mu.Lock()
	if cm.loop != nil {
		cm.mu.Unlock()
		cancel()
		toolSet.Cleanup()
		existingModel := cm.modelID
		if existingModel != "" && modelID != "" && existingModel != modelID {
			return fmt.Errorf("%w: conversation already uses model %s; requested %s", errConversationModelMismatch, existingModel, modelID)
		}
		return nil
	}
	// Check if we need to persist the model (for conversations created before model column existed)
	needsPersist := cm.modelID == "" && modelID != ""
	cm.loopGeneration = generation
	cm.loop = loopInstance
	cm.loopCancel = cancel
	cm.loopCtx = processCtx
	loopDone := make(chan struct{})
	cm.loopDone = loopDone
	cm.modelID = modelID
	cm.loopSourceID = sourceID
	cm.loopSourceRevision = sourceRevision
	cm.toolSet = toolSet
	cm.turnToolConfig = toolSetConfig
	cm.turnExecutableTools = executableTools
	// The cwd was read at the top of this function and baked into the toolset,
	// but building one takes a while (DB reads, tool construction) and none of
	// that happens under cm.mu — a SetCwd could have landed in between. It would
	// have found cm.toolSet still nil and skipped the toolset update, leaving the
	// tools pinned to a directory the conversation has already left, behind an
	// HTTP 200. Re-read the authoritative value here, in the same critical
	// section that publishes the toolset, so whichever of the two runs last
	// agrees with the other. (The agentWorking guard does not cover this:
	// AcceptUserMessage calls ensureLoop before it marks the agent working.)
	if cm.cwd != "" && cm.cwd != cwd {
		toolSet.WorkingDir().Set(cm.cwd)
	}
	cm.mu.Unlock()

	// Persist model for legacy conversations
	if needsPersist {
		if err := database.UpdateConversationModel(context.Background(), conversationID, modelID); err != nil {
			logger.Error("failed to persist model for legacy conversation", "error", err)
		}
	}

	go func() {
		defer close(loopDone)
		err := loopInstance.Go(processCtx)
		if err == nil || err == context.DeadlineExceeded || err == context.Canceled {
			return
		}
		if logger != nil {
			logger.Error("Conversation loop stopped", "error", err)
		} else {
			slog.Default().Error("Conversation loop stopped", "error", err)
		}
		cm.handleFatalLoopExit(loopInstance, generation)
	}()

	return nil
}

func (cm *ConversationManager) handleFatalLoopExit(loopInstance *loop.Loop, generation uint64) {
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()

	// This runs inside the loop goroutine before its deferred close(loopDone).
	// Never wait for an existing teardown here: cancel/reset may be waiting for
	// that very loopDone. Their generation invalidation makes this exit stale,
	// so the identity check below must simply return and let the defer unblock
	// the owner.
	cm.mu.Lock()
	if cm.loop != loopInstance || cm.loopGeneration != generation {
		cm.mu.Unlock()
		return
	}
	detached := cm.detachLoopLocked()
	detached.done = nil // this is the loop goroutine; loopDone closes after we return
	cm.hydrated = false
	cm.hasConversationEvents = false
	cm.mu.Unlock()

	detached.stop()
	// The turn records no end, which would drain the queue.
	cm.markUndrainable(context.Background())
	cm.SetAgentWorking(false)
	cm.finishLoopTeardownLocked(detached.generation)
}

func (cm *ConversationManager) stopLoop() {
	cm.resetLoop(false)
}

// ResetLoop drops the in-memory LLM loop so the next turn hydrates from the DB.
func (cm *ConversationManager) ResetLoop() {
	cm.resetLoop(true)
}

// resetLoop establishes a lifecycle boundary before cancelling the old loop.
// It releases loopLifecycleMu while waiting so the dying loop can finish, but
// loopTearingDown prevents any replacement from being installed in that gap.
func (cm *ConversationManager) resetLoop(markUnhydrated bool) {
	_ = cm.resetLoopAfter(markUnhydrated, func() error { return nil })
}

// resetLoopAfter is resetLoop preceded by mutate, which runs under
// loopLifecycleMu so no turn can start while it runs. If mutate fails, the
// loop is left alone and the error returned.
func (cm *ConversationManager) resetLoopAfter(markUnhydrated bool, mutate func() error) error {
	cm.cancelIdleCompaction()
	cm.loopLifecycleMu.Lock()
	cm.waitForLoopTeardownLocked()
	if err := mutate(); err != nil {
		cm.loopLifecycleMu.Unlock()
		return err
	}

	cm.mu.Lock()
	if markUnhydrated {
		cm.hydrated = false
		cm.hasConversationEvents = false
	}
	if cm.loop == nil {
		cm.mu.Unlock()
		cm.loopLifecycleMu.Unlock()
		return nil
	}
	detached := cm.detachLoopLocked()
	cm.mu.Unlock()
	cm.loopLifecycleMu.Unlock()

	detached.stop()
	cm.loopLifecycleMu.Lock()
	cm.finishLoopTeardownLocked(detached.generation)
	cm.loopLifecycleMu.Unlock()
	return nil
}

// StartNewGeneration has bump move the conversation to a new generation,
// drops the loop, and hydrates the new generation, so it starts with its
// system prompt. Like ApplySettings, it first stops a running turn the way
// the cancel button does, so the turn ends in the old generation, and holds
// queued messages back for the caller to drain into the new one. A turn
// that starts after the stop fails it with errAgentWorking rather than
// being abandoned by the reset.
func (cm *ConversationManager) StartNewGeneration(ctx context.Context, bump func() error) error {
	cm.modelSettingsMu.Lock()
	defer cm.modelSettingsMu.Unlock()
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
			return fmt.Errorf("stop the running turn: %w", err)
		}
	}
	// Bump under the loop lifecycle lock, so a turn starts either before it
	// (and is refused here) or after it, hydrating the new generation first.
	err := cm.resetLoopAfter(true, func() error {
		if cm.IsAgentWorking() {
			return errAgentWorking
		}
		return bump()
	})
	if err != nil {
		return err
	}
	if err := cm.Hydrate(ctx); err != nil {
		return fmt.Errorf("hydrate after generation bump: %w", err)
	}
	return nil
}

const operationCancelledText = "[Operation cancelled]"

// CancelConversation cancels the active loop, clears queued user work, and
// synchronously ends its turn.
func (cm *ConversationManager) CancelConversation(ctx context.Context) error {
	return cm.cancelConversation(ctx, true, "")
}

// SendQueuedNow interrupts the active turn without clearing its durable queue,
// then starts draining from the FIFO head.
func (cm *ConversationManager) SendQueuedNow(ctx context.Context, queuedID string) error {
	if err := cm.cancelConversation(ctx, false, queuedID); err != nil {
		return err
	}
	go cm.drainPendingMessages()
	return nil
}

// cancelConversation cancels the active loop and synchronously ends its turn.
// When clearQueued is false, queued_messages survive the interruption so the
// caller (SendQueuedNow, ApplySettings, StartNewGeneration) can feed them
// afterward; and if no turn is running once it holds the lifecycle lock,
// because the turn ended on its own since the caller looked, it does nothing,
// rather than end that turn a second time.
// The loop records the complete tool-result batch, including partial output from
// cancelled tools, before this method writes the end-of-turn marker.
func (cm *ConversationManager) cancelConversation(ctx context.Context, clearQueued bool, sendQueuedID string) error {
	cm.cancelIdleCompaction()
	cm.loopLifecycleMu.Lock()
	cm.waitForLoopTeardownLocked()
	if sendQueuedID != "" {
		conversation, err := cm.db.GetConversationByID(ctx, cm.conversationID)
		if err != nil {
			cm.loopLifecycleMu.Unlock()
			return err
		}
		queued, err := db.ParseQueuedMessagesStrict(conversation.QueuedMessages)
		if err != nil {
			cm.loopLifecycleMu.Unlock()
			return err
		}
		if len(queued) == 0 || queued[0].ID != sendQueuedID {
			cm.loopLifecycleMu.Unlock()
			return fmt.Errorf("queued message is no longer first")
		}
		if queued[0].Kind == db.QueuedMessageKindTranscription && queued[0].State != db.QueuedMessageStateReady {
			cm.loopLifecycleMu.Unlock()
			return fmt.Errorf("transcription is not ready")
		}
	}

	cm.mu.Lock()
	if !clearQueued && !cm.agentWorking {
		cm.mu.Unlock()
		cm.loopLifecycleMu.Unlock()
		return nil
	}
	if cm.loop == nil {
		wasCancelling := cm.cancelling
		if clearQueued {
			cm.hydrated = false
			cm.hasConversationEvents = false
		}
		cm.mu.Unlock()

		persistCtx := context.WithoutCancel(ctx)
		if err := cm.db.ClearConversationRuntimeState(persistCtx, cm.conversationID); err != nil {
			cm.loopLifecycleMu.Unlock()
			return fmt.Errorf("failed to clear idle conversation state: %w", err)
		}
		cm.mu.Lock()
		cm.cancelling = true
		cm.mu.Unlock()
		cm.syncAgentWorking(false)
		cm.mu.Lock()
		cm.cancelling = wasCancelling
		cm.mu.Unlock()
		if clearQueued {
			if _, err := cm.db.ClearQueuedMessages(persistCtx, cm.conversationID); err != nil {
				cm.loopLifecycleMu.Unlock()
				return fmt.Errorf("failed to clear queued messages: %w", err)
			}
		}
		cm.loopLifecycleMu.Unlock()
		cm.logger.Info("No active loop to cancel", "clear_queued", clearQueued)
		return nil
	}
	detached := cm.detachLoopLocked()
	cm.cancelling = true
	cm.hydrated = false
	cm.hasConversationEvents = false
	cm.mu.Unlock()
	cm.loopLifecycleMu.Unlock()

	cm.logger.Info("Cancelling conversation", "clear_queued", clearQueued)
	persistCtx := context.WithoutCancel(ctx)
	if clearQueued {
		if conv, err := cm.db.GetConversationByID(persistCtx, cm.conversationID); err != nil {
			cm.logger.Error("Failed to read queued messages on cancel", "error", err)
		} else if conv.QueuedMessages != "" && conv.QueuedMessages != "[]" {
			if _, err := cm.db.ClearQueuedMessages(persistCtx, cm.conversationID); err != nil {
				cm.logger.Error("Failed to clear queued messages on cancel", "error", err)
			}
		}
	}

	detached.stop()

	// No replacement can have been installed while loopTearingDown was true.
	// Reacquire the lifecycle lock before publishing the end marker and reopen
	// the boundary only after that marker has committed.
	cm.loopLifecycleMu.Lock()
	defer cm.loopLifecycleMu.Unlock()
	defer cm.finishLoopTeardownLocked(detached.generation)

	endTurnMessage := llm.Message{
		Role:      llm.MessageRoleAssistant,
		Content:   []llm.Content{{Type: llm.ContentTypeText, Text: operationCancelledText}},
		EndOfTurn: true,
	}
	if err := cm.recordMessage(persistCtx, endTurnMessage, "", llm.Usage{}, nil); err != nil {
		cm.logger.Error("Failed to record end turn message", "error", err)
		return fmt.Errorf("failed to record end turn message: %w", err)
	}

	cm.SetAgentWorking(false)
	return nil
}

// GitInfoUserData is the structured data stored in user_data for gitinfo messages.
type GitInfoUserData struct {
	Machine  string `json:"machine"`
	Worktree string `json:"worktree"`
	Branch   string `json:"branch"`
	Commit   string `json:"commit"`
	Subject  string `json:"subject"`
	Text     string `json:"text"` // Human-readable description
}

// recordGitStateChange creates a gitinfo message for a newly committed tip.
// This message is visible to users in the UI but is not sent to the LLM.
func (cm *ConversationManager) recordGitStateChange(ctx context.Context, state *gitstate.GitState) {
	if state == nil || !state.IsRepo {
		return
	}

	// Create a gitinfo message with the state description
	message := llm.Message{
		Role:    llm.MessageRoleAssistant,
		Content: []llm.Content{{Type: llm.ContentTypeText, Text: state.String()}},
	}

	userData := GitInfoUserData{
		Worktree: state.Worktree,
		Branch:   state.Branch,
		Commit:   state.FullCommit,
		Subject:  state.Subject,
		Text:     state.String(),
	}

	now := time.Now()
	createdMsg, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: cm.conversationID,
		Type:           db.MessageTypeGitInfo,
		CreatedAt:      &now,
		LLMData:        message,
		UserData:       userData,
		UsageData:      llm.Usage{},
	})
	if err != nil {
		cm.logger.Error("Failed to record git state change", "error", err)
		return
	}

	cm.logger.Debug("Recorded git state change", "state", state.String())

	// Notify subscribers so the UI updates
	go cm.notifyGitStateChange(context.WithoutCancel(ctx), createdMsg)
}

// ModelChangeUserData is the structured data stored in user_data for
// modelchange marker messages recorded when a conversation switches models
// and/or reasoning level, or enables a tool (ToolEnabled). The Reasoning*
// fields carry user-facing level names ("off", "low", ..., or "default" for
// the service default); they are empty when reasoning didn't change.
type ModelChangeUserData struct {
	From          string `json:"from,omitempty"`
	To            string `json:"to,omitempty"`
	ReasoningFrom string `json:"reasoning_from,omitempty"`
	ReasoningTo   string `json:"reasoning_to,omitempty"`
	// FromDisplay/ToDisplay are the human-friendly model names (e.g. "Claude
	// Opus 4.8") the UI shows instead of raw ids. Empty when unknown or when
	// the model didn't change; the UI falls back to From/To.
	FromDisplay string `json:"from_display,omitempty"`
	ToDisplay   string `json:"to_display,omitempty"`
	// ProfileTo is set when the conversation switched profiles (see
	// ApplySettings).
	ProfileTo string `json:"profile_to,omitempty"`
	// ToolsOn/ToolsOff list the tools a settings change turned on and off.
	ToolsOn  []string `json:"tools_on,omitempty"`
	ToolsOff []string `json:"tools_off,omitempty"`
	// CompactNudgeTokens is the new compaction nudge threshold, if it changed.
	CompactNudgeTokens int `json:"compact_nudge_tokens,omitempty"`
	// SystemPromptChanged means a new system prompt follows the marker.
	SystemPromptChanged bool `json:"system_prompt_changed,omitempty"`
	// PromptRefresh means the marker is an automatic prompt refresh, whose
	// Text explains what changed; the UI shows that instead of a chip. A
	// settings change keeps its chips even when it changed the prompt.
	PromptRefresh bool `json:"prompt_refresh,omitempty"`
	// Previous are the settings before the change, which a fork from before
	// the marker goes back to (see applyForkPointModelState).
	Previous *ConversationSettings `json:"previous,omitempty"`
	Text     string                `json:"text"`
}

// GetThinkingLevel returns the conversation's current user-facing reasoning
// level name ("" means the service default).
func (cm *ConversationManager) GetThinkingLevel() string {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.conversationOptions.ThinkingLevel
}

// reasoningDisplayName maps a stored reasoning level to a user-facing name,
// rendering the empty (service-default) value as "default".
func reasoningDisplayName(level string) string {
	if level == "" {
		return "default"
	}
	return level
}

// Cwd returns the conversation's current working directory.
func (cm *ConversationManager) Cwd() string {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	return cm.cwd
}

// HostDir is the conversation's working directory on this host: its cwd, or
// for a VM conversation, whose cwd is on the VM, its scratch directory here.
// Guidance files, skills, and files sent to the user come from here.
func (cm *ConversationManager) HostDir() string {
	if cm.toolSetConfig.VM != nil {
		return cm.toolSetConfig.HostDir
	}
	return cm.Cwd()
}

// errAgentWorking is returned by SetCwd when a turn is in flight. Moving the
// working directory then would change the ground under a running bash command.
var errAgentWorking = errors.New("agent is working")

// SetCwd moves the conversation to dir: the directory the agent's tools run in
// and the one the status bar shows. It is the user-driven counterpart of the
// agent's own change_dir tool, and has to reach the same three places that tool
// does, or the user and the agent end up disagreeing about where they are:
//
//  1. the conversation row, which the UI reads and which a future loop is
//     hydrated from;
//  2. the live toolset's working directory, so the very next bash command lands
//     in the new directory rather than the one baked in at loop build time
//     (this is the part a plain DB write would miss);
//  3. the message log, as an in-context user message — the agent has the old
//     directory in its history (the system prompt's "Initial pwd", and every
//     tool result so far) and will keep resolving relative paths against it
//     unless it is told. A marker excluded from context would move the tools
//     out from under an agent that still believes it is elsewhere.
//
// Returns errAgentWorking if a turn is in flight. Callers check this too, for a
// better error message, but the authoritative check is the one here: it shares
// a critical section with the move, so a turn that starts between the caller's
// check and this one cannot slip through.
func (cm *ConversationManager) SetCwd(ctx context.Context, dir string) error {
	cm.cwdMu.Lock()
	defer cm.cwdMu.Unlock()

	cm.mu.Lock()
	if cm.agentWorking {
		cm.mu.Unlock()
		return errAgentWorking
	}
	old := cm.cwd
	toolSet := cm.toolSet
	if old == dir {
		cm.mu.Unlock()
		return nil
	}
	// Move the in-memory cwd inside the same critical section as the check, so
	// a turn starting concurrently either sees the new directory or is refused.
	// The DB write below can fail, in which case we roll this back.
	cm.cwd = dir
	cm.mu.Unlock()

	if err := cm.db.UpdateConversationCwd(ctx, cm.conversationID, dir); err != nil {
		cm.mu.Lock()
		cm.cwd = old
		cm.mu.Unlock()
		return fmt.Errorf("failed to persist working directory: %w", err)
	}

	// The toolset only exists once a loop has been built. Until then there is
	// nothing to update: ensureLoop reads cm.cwd when it builds one, and
	// cwdMu keeps a concurrent SetCwd from interleaving with this one.
	if toolSet != nil {
		toolSet.WorkingDir().Set(dir)
	}

	if cm.server != nil && cm.server.chatSpecificGraphsEnabled.Load() {
		cm.noteCheckoutEdit(ctx, cm.toolSetConfig.VM, dir)
	}

	// The move has happened by this point: the row and the tools are both in the
	// new directory, and neither can be taken back (the tools may already have
	// run something there). A failed notice therefore must not be reported as a
	// failed move — answering 500 here would invite a retry of a change that has
	// already applied. Log it instead: the cost is an agent that has to work the
	// new directory out from its next tool result, not a wrong directory.
	if err := cm.recordCwdChangeNotice(ctx, old, dir); err != nil {
		cm.logger.Error("working directory moved, but the agent was not told",
			"conversationID", cm.conversationID, "from", old, "to", dir, "error", err)
	}
	return nil
}

// recordCwdChangeNotice tells the agent, in context, that the user moved the
// conversation. User-role because it is the user's action and the agent has to
// act on it; consecutive user messages are already ordinary here (queued turns
// and compaction summaries both produce them).
func (cm *ConversationManager) recordCwdChangeNotice(ctx context.Context, from, to string) error {
	text := fmt.Sprintf("[The user changed the working directory to %s. Use it for subsequent commands and relative paths.]", to)
	if from != "" {
		text = fmt.Sprintf("[The user changed the working directory from %s to %s. Use the new one for subsequent commands and relative paths.]", from, to)
	}
	message := llm.Message{
		Role:    llm.MessageRoleUser,
		Content: []llm.Content{{Type: llm.ContentTypeText, Text: text}},
	}
	createdMsg, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: cm.conversationID,
		Type:           db.MessageTypeUser,
		LLMData:        message,
		UserData:       map[string]any{"cwd_change": true, "from": from, "to": to},
		UsageData:      llm.Usage{},
	})
	if err != nil {
		return fmt.Errorf("failed to record working directory change: %w", err)
	}
	cm.Touch()

	// Persisting is not enough. A live loop holds its own in-memory history and
	// only rebuilds it from the DB when it is constructed; between turns it
	// survives, so a row written here would stay invisible to the model until
	// something dropped the loop (a model switch, a compaction, eviction). Splice
	// it in directly — the message must be seen by the NEXT request without
	// provoking a turn of its own, which rules out QueueUserMessage.
	//
	// Safe against a concurrent turn because the only caller, SetCwd, holds
	// cwdMu and has already established the agent is idle under cm.mu.
	cm.mu.Lock()
	liveLoop := cm.loop
	cm.mu.Unlock()
	if liveLoop != nil {
		liveLoop.AppendHistory(message)
	}

	var conversation generated.Conversation
	err = cm.db.Queries(ctx, func(q *generated.Queries) error {
		var qerr error
		conversation, qerr = q.GetConversation(ctx, cm.conversationID)
		return qerr
	})
	if err != nil {
		return fmt.Errorf("failed to get conversation for cwd change notification: %w", err)
	}
	cm.publishStream(createdMsg.SequenceID, StreamResponse{
		Messages:     toAPIMessages([]generated.Message{*createdMsg}),
		Conversation: &conversation,
	})
	return nil
}

// recordModelCommandInfo records an informational modelchange marker (bare
// /model output, already-using notice, or an error) that does not switch the
// model. From and To are left empty.
func (cm *ConversationManager) recordModelCommandInfo(ctx context.Context, text string) error {
	return cm.recordModelChangeMarker(ctx, ModelChangeUserData{Text: text})
}

// recordModelChangeMarker persists and broadcasts a modelchange marker.
func (cm *ConversationManager) recordModelChangeMarker(ctx context.Context, userData ModelChangeUserData) error {
	message := llm.Message{
		Role:    llm.MessageRoleAssistant,
		Content: []llm.Content{{Type: llm.ContentTypeText, Text: userData.Text}},
	}

	createdMsg, err := cm.db.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID:      cm.conversationID,
		Type:                db.MessageTypeModelChange,
		LLMData:             message,
		UserData:            userData,
		UsageData:           llm.Usage{},
		ExcludedFromContext: true,
	})
	if err != nil {
		return fmt.Errorf("failed to record model change: %w", err)
	}
	cm.Touch()

	var conversation generated.Conversation
	err = cm.db.Queries(ctx, func(q *generated.Queries) error {
		var qerr error
		conversation, qerr = q.GetConversation(ctx, cm.conversationID)
		return qerr
	})
	if err != nil {
		return fmt.Errorf("failed to get conversation for model change notification: %w", err)
	}
	cm.publishStream(createdMsg.SequenceID, StreamResponse{
		Messages:     toAPIMessages([]generated.Message{*createdMsg}),
		Conversation: &conversation,
	})
	return nil
}

// notifyGitStateChange publishes a gitinfo message to subscribers.
func (cm *ConversationManager) notifyGitStateChange(ctx context.Context, msg *generated.Message) {
	var conversation generated.Conversation
	err := cm.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		conversation, err = q.GetConversation(ctx, cm.conversationID)
		return err
	})
	if err != nil {
		cm.logger.Error("Failed to get conversation for git state notification", "error", err)
		return
	}

	apiMessages := toAPIMessages([]generated.Message{*msg})
	streamData := StreamResponse{
		Messages:     apiMessages,
		Conversation: &conversation,
	}
	cm.publishStream(msg.SequenceID, streamData)
}
