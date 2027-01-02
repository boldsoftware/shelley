package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"tailscale.com/util/singleflight"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/exeenv"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/mcp"
	"shelley.exe.dev/modelproviders"
	"shelley.exe.dev/models"
	"shelley.exe.dev/server/notifications"
	"shelley.exe.dev/server/resource"
	"shelley.exe.dev/siwc"
	"shelley.exe.dev/subpub"
	"shelley.exe.dev/ui"
	"shelley.exe.dev/version"
)

// APIMessage is the message format sent to clients
// TODO: We could maybe omit llm_data when display_data is available
type APIMessage struct {
	MessageID      string  `json:"message_id"`
	ConversationID string  `json:"conversation_id"`
	SequenceID     int64   `json:"sequence_id"`
	Type           string  `json:"type"`
	LlmData        *string `json:"llm_data,omitempty"`
	UserData       *string `json:"user_data,omitempty"`
	UsageData      *string `json:"usage_data,omitempty"`
	// OtherUsageData is a JSON array of llm.PurposedUsage: usage from indirect
	// LLM calls affiliated with this message (compaction summarization,
	// LLM-backed tools). Nil when none. Slug-generation usage rides on its own
	// appended slug marker message rather than on the message that triggered it,
	// because message rows are append-only.
	OtherUsageData *string   `json:"other_usage_data,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	DisplayData    *string   `json:"display_data,omitempty"`
	Generation     int64     `json:"generation"`
	EndOfTurn      *bool     `json:"end_of_turn,omitempty"`
	// LLMAPIURL and ModelName identify which LLM produced this message's
	// usage data; ForkedFromMessageID points at the source message a fork
	// copy came from (nil for originally-incurred messages). Together they
	// let clients attribute and de-duplicate usage across forks.
	LLMAPIURL           *string `json:"llm_api_url,omitempty"`
	ModelName           *string `json:"model_name,omitempty"`
	ForkedFromMessageID *string `json:"forked_from_message_id,omitempty"`
	// UserEmail is the exe.dev account that authored a user message (from the
	// X-ExeDev-Email header the HTTPS proxy stamps). Only user messages carry
	// it; nil otherwise (agent/tool/system rows, or direct/unauthenticated
	// access without the header).
	UserEmail *string `json:"user_email,omitempty"`
	// ExternalMessageID is the channel's id for a user message that came
	// from an external chat, such as the user's phone.
	ExternalMessageID *string `json:"external_message_id,omitempty"`
	// TurnEnd is what was learned about a turn after it ended, on a slug
	// marker appended after the turn.
	TurnEnd *db.TurnEnd `json:"turn_end,omitempty"`
}

const outlineLabelTextLimit = 1024

type outlineMessage struct {
	MessageID         string      `json:"message_id"`
	ConversationID    string      `json:"conversation_id"`
	SequenceID        int64       `json:"sequence_id"`
	Type              string      `json:"type"`
	LlmData           *string     `json:"llm_data,omitempty"`
	UserData          *string     `json:"user_data,omitempty"`
	Generation        int64       `json:"generation"`
	EndOfTurn         *bool       `json:"end_of_turn,omitempty"`
	ExternalMessageID *string     `json:"external_message_id,omitempty"`
	TurnEnd           *db.TurnEnd `json:"turn_end,omitempty"`
}

// outlineMessages reduces message rows to what the conversation outline needs:
// text blocks for labels, and a small allowlist of user metadata for source
// categorization. Tool inputs, results, thinking, and usage payloads stay out.
func outlineMessages(messages []generated.ListConversationOutlineMessagesRow) []outlineMessage {
	result := make([]outlineMessage, 0, len(messages))
	for _, msg := range messages {
		llmData := outlineLLMData(msg.LlmData, msg.Type == string(db.MessageTypeAgent))
		api := outlineMessage{
			MessageID:         msg.MessageID,
			ConversationID:    msg.ConversationID,
			SequenceID:        msg.SequenceID,
			Type:              msg.Type,
			LlmData:           llmData,
			UserData:          outlineUserData(msg.UserData),
			Generation:        msg.Generation,
			ExternalMessageID: msg.ExternalMessageID,
		}
		if msg.Type == string(db.MessageTypeAgent) && msg.LlmData != nil {
			var parsed struct {
				EndOfTurn bool `json:"EndOfTurn"`
			}
			if json.Unmarshal([]byte(*msg.LlmData), &parsed) == nil {
				api.EndOfTurn = &parsed.EndOfTurn
			}
		}
		if msg.TurnEnd != nil {
			var turnEnd db.TurnEnd
			if json.Unmarshal([]byte(*msg.TurnEnd), &turnEnd) == nil {
				api.TurnEnd = &turnEnd
			}
		}
		result = append(result, api)
	}
	return result
}

func outlineLLMData(raw *string, agent bool) *string {
	if raw == nil {
		return nil
	}
	var message struct {
		Content []struct {
			Type    llm.ContentType
			Text    string
			Display any
		} `json:"Content"`
	}
	if json.Unmarshal([]byte(*raw), &message) != nil {
		return nil
	}
	type textContent struct {
		Type llm.ContentType
		Text string `json:"Text,omitempty"`
	}
	content := make([]textContent, 0, len(message.Content))
	for _, item := range message.Content {
		// The web client uses the presence of a result to classify user rows.
		if item.Type == llm.ContentTypeToolResult {
			content = append(content, textContent{Type: item.Type})
			continue
		}
		if item.Type != llm.ContentTypeText || item.Text == "" || isAppContext(llm.Content{Display: item.Display}) {
			continue
		}
		text := item.Text
		if agent {
			text = llm.StripInlineCitationMarkers(text)
		}
		if len([]rune(text)) > outlineLabelTextLimit {
			text = string([]rune(text)[:outlineLabelTextLimit]) + "…"
		}
		content = append(content, textContent{Type: item.Type, Text: text})
	}
	data, err := json.Marshal(struct {
		Content []textContent `json:"Content"`
	}{content})
	if err != nil {
		return nil
	}
	encoded := string(data)
	return &encoded
}

func outlineUserData(raw *string) *string {
	if raw == nil || *raw == "" {
		return nil
	}
	var data map[string]any
	if json.Unmarshal([]byte(*raw), &data) != nil {
		return nil
	}
	keep := map[string]any{}
	// Brief view distinguishes typed messages from notices by key presence.
	for key := range data {
		keep[key] = nil
	}
	for _, key := range []string{
		"background_job_id", "background_job_check_in", "command", "exit_code",
		"duration", "log_path", "tail", "stopped_by_user",
		"sender_conversation_id", "sender_slug", "sender_relationship", "sender_via",
		"automated_source", "automated_conversation_id",
		"mcp_server_change", "server_name",
		"compaction_carried", "carried_from_sequence_id", "live_delivery_id",
		"distilled", "distill_status", "distill_method", "context_nudge",
	} {
		if value, ok := data[key]; ok {
			keep[key] = value
		}
	}
	if squishes, ok := data["squishes"].([]any); ok && len(squishes) > 0 {
		keep["squishes"] = make([]struct{}, len(squishes))
	}
	if trims, ok := data["trims"].([]any); ok && len(trims) > 0 {
		keep["trims"] = make([]struct{}, len(trims))
	}
	if len(keep) == 0 {
		return nil
	}
	encoded, err := json.Marshal(keep)
	if err != nil {
		return nil
	}
	result := string(encoded)
	return &result
}

// ConversationState represents the current state of a conversation.
// This is broadcast to all subscribers whenever the state changes.
type ConversationState struct {
	ConversationID string `json:"conversation_id"`
	Working        bool   `json:"working"`
	Model          string `json:"model,omitempty"`
}

// ConversationWithState is a conversation list item as the UI gets it: the
// list query's row plus git metadata from the filesystem.
type ConversationWithState struct {
	db.ConversationListItem
	// Shared attention watermark; user-specific read state is added only to
	// the ordinary REST list response.
	LastAttentionAt int64  `json:"last_attention_at,omitempty"`
	ReadAt          *int64 `json:"read_at,omitempty"`
	UnreadAt        int64  `json:"unread_at,omitempty"`
	Unread          *bool  `json:"unread,omitempty"`
	Working         bool   `json:"working"`
	GitRepoRoot     string `json:"git_repo_root,omitempty"`
	GitWorktreeRoot string `json:"git_worktree_root,omitempty"`
	GitCommit       string `json:"git_commit,omitempty"`
	GitSubject      string `json:"git_subject,omitempty"`
	// SearchSnippet is set on hits from /api/conversations/search. Matched
	// terms are wrapped in \x02..\x03 sentinels (see db.SnippetMarkStart /
	// SnippetMarkEnd) so the UI can substitute spans without HTML injection.
	SearchSnippet          string `json:"search_snippet,omitempty"`
	SearchSnippetMessageID string `json:"search_snippet_message_id,omitempty"`
}

// StreamResponse represents the response format for conversation streaming
type StreamResponse struct {
	ChatGraphChanged   string                                `json:"chat_graph_changed,omitempty"`
	HTMLChanged        string                                `json:"html_changed,omitempty"`
	ConversationReads  *db.ConversationReads                 `json:"conversation_reads,omitempty"`
	ConversationRead   *generated.ConversationReadMarkersRow `json:"conversation_read,omitempty"`
	ConversationUnread *generated.ConversationUnreadMarksRow `json:"conversation_unread,omitempty"`
	// readUserID is never serialized; it filters private read frames.
	readUserID       string
	ModelsChanged    bool `json:"models_changed,omitempty"`
	WorkspaceChanged bool `json:"workspace_changed,omitempty"`
	// Customizations is every task's install-custom state, sent on connect
	// and whenever it changes.
	Customizations *[]customization `json:"customizations,omitempty"`
	// ConversationID identifies which conversation this per-conversation
	// event belongs to. The unified /api/stream2 delivers events for all
	// active conversations on a single connection; clients route by this
	// field. Server-wide events (heartbeat, list patches)
	// leave it empty.
	ConversationID    string                  `json:"conversation_id,omitempty"`
	Messages          []APIMessage            `json:"messages,omitempty"`
	Conversation      *generated.Conversation `json:"conversation,omitempty"`
	ConversationState *ConversationState      `json:"conversation_state,omitempty"`
	ContextWindowSize uint64                  `json:"context_window_size,omitempty"`
	// ConversationListPatch is set when requested conversation-list JSON Patch diffs are available.
	ConversationListPatch *ConversationListPatchEvent `json:"conversation_list_patch,omitempty"`
	// Heartbeat indicates this is a heartbeat message (no new data, just keeping connection alive)
	Heartbeat bool `json:"heartbeat,omitempty"`
	// UIBuild is the server's UI build (ui.BuildID), sent on each /api/stream2
	// connection so a page from an older build reloads.
	UIBuild string `json:"ui_build,omitempty"`
	// NotificationEvent is set when a notification-worthy event occurs (e.g. agent finished).
	NotificationEvent *notifications.Event `json:"notification_event,omitempty"`
	// ResourceStatus is global, including an immediate snapshot of each kind on reconnect.
	ResourceStatus *resource.Status  `json:"resource_status,omitempty"`
	HookHealth     *HookHealthStatus `json:"hook_health,omitempty"`
	// ToolProgress is set when a running tool reports partial output.
	ToolProgress *llm.ToolProgress `json:"tool_progress,omitempty"`
	// StreamDelta is set when the LLM streams partial text content.
	StreamDelta *llm.StreamDelta `json:"stream_delta,omitempty"`
	// streamDeltas batches partial updates inside the server. SSE writers
	// expand it back into the established StreamDelta wire format.
	streamDeltas []llm.StreamDelta
	// MaxSequenceID, when non-zero, reports the highest message sequence_id
	// known for this conversation. Set by the REST GET /api/conversation/<id>
	// handler (computed from the returned message list) so the client can
	// initialize its known-max cursor. Stream events leave this 0; clients
	// derive max from delivered messages.
	MaxSequenceID int64 `json:"max_sequence_id,omitempty"`
	// HasOlder, on a GET /api/conversation/<id>?tail= page, says the
	// conversation has rows before the page's first message; fetch them
	// with ?before_sequence_id=<that sequence_id>&tail=N.
	HasOlder bool `json:"has_older,omitempty"`
	// SnapshotComplete marks the boundary between the stream's initial
	// replay and live updates. Sent exactly once per connection,
	// unconditionally — even when the replay is empty. Clients can use
	// it to hide a loading spinner, or — for "peek and disconnect" use
	// cases like notification previews — to close the connection.
	SnapshotComplete bool `json:"snapshot_complete,omitempty"`
}

// LLMProvider is an interface for getting LLM services
type LLMProvider interface {
	GetService(modelID string) (llm.Service, error)
	GetAvailableModels() []string
	GetWorkhorseService(conversationModelID string) (llm.Service, error)
	HasModel(modelID string) bool
	GetModelInfo(modelID string) *models.ModelInfo
	RefreshCustomModels() error
}

// NewLLMServiceManager creates a new LLM service manager from config.
func NewLLMServiceManager(cfg *LLMConfig) LLMProvider {
	manager, err := models.NewManager(&models.Config{
		Models:              cfg.Models,
		TranscriptionModels: cfg.TranscriptionModels,
		Logger:              cfg.Logger,
		DB:                  cfg.DB,
		HTTPC:               cfg.HTTPC,
	})
	if err != nil {
		cfg.Logger.Error("Failed to create models manager", "error", err)
	}
	return manager
}

// toAPIMessages converts database messages to API messages.
// Image data is replaced with URLs and opaque provider continuation metadata
// is stripped from llm_data before it is sent to clients.
func toAPIMessages(messages []generated.Message) []APIMessage {
	apiMessages := make([]APIMessage, len(messages))
	for i, msg := range messages {
		// llmData and endOfTurn both come from a single parse of llm_data
		// (see llmDataForAPI). On big conversations this loop runs over every
		// message in the history, so parsing the JSON once instead of once
		// per concern (image stripping + end-of-turn) is a meaningful saving.
		llmData, endOfTurnPtr := llmDataForAPI(msg.LlmData, msg.Type, msg.MessageID)

		apiMsg := APIMessage{
			MessageID:           msg.MessageID,
			ConversationID:      msg.ConversationID,
			SequenceID:          msg.SequenceID,
			Type:                msg.Type,
			LlmData:             llmData,
			UserData:            msg.UserData,
			UsageData:           msg.UsageData,
			OtherUsageData:      msg.OtherUsageData,
			CreatedAt:           msg.CreatedAt,
			DisplayData:         msg.DisplayData,
			Generation:          msg.Generation,
			EndOfTurn:           endOfTurnPtr,
			LLMAPIURL:           msg.LlmApiUrl,
			ModelName:           msg.ModelName,
			ForkedFromMessageID: msg.ForkedFromMessageID,
			UserEmail:           msg.UserEmail,
			ExternalMessageID:   msg.ExternalMessageID,
		}
		if msg.TurnEnd != nil {
			var turnEnd db.TurnEnd
			if err := json.Unmarshal([]byte(*msg.TurnEnd), &turnEnd); err == nil {
				apiMsg.TurnEnd = &turnEnd
			}
		}
		apiMessages[i] = apiMsg
	}
	return apiMessages
}

// llmDataForAPI prepares a message's llm_data for the API in a single JSON
// parse, returning client-safe data plus the end-of-turn flag for agent
// messages. It combines what stripImageDataFromLLMData and
// extractEndOfTurn did separately, each of which unmarshalled the full
// message; doing it once halves the JSON work in the per-conversation
// backfill, which dominates stream connect time for long conversations.
//
// On any parse error it falls back to returning llm_data unchanged with no
// end-of-turn flag, matching the prior helpers' lenient behavior.
func llmDataForAPI(llmData *string, msgType, messageID string) (*string, *bool) {
	if llmData == nil {
		return nil, nil
	}
	var msg llm.Message
	if err := json.Unmarshal([]byte(*llmData), &msg); err != nil {
		return llmData, nil
	}

	var endOfTurnPtr *bool
	if msgType == string(db.MessageTypeAgent) {
		eot := msg.EndOfTurn
		endOfTurnPtr = &eot
	}

	changed := stripImageDataFromContents(msg.Content, messageID)
	if msg.GeminiInteractionsSteps != nil {
		msg.GeminiInteractionsSteps = nil
		changed = true
	}
	for i := range msg.Content {
		if msgType == string(db.MessageTypeAgent) && msg.Content[i].Type == llm.ContentTypeText {
			// Stripping shifts the text under any Citations annotation, whose
			// start_index/end_index are relative to the raw text. No client
			// places citations by offset — they render one marker per cited
			// URL — but anything that starts to must rebase them here.
			if stripped := llm.StripInlineCitationMarkers(msg.Content[i].Text); stripped != msg.Content[i].Text {
				msg.Content[i].Text = stripped
				changed = true
			}
		}
		if msgType == string(db.MessageTypeAgent) && msg.Content[i].Type == llm.ContentTypeToolUse && msg.Content[i].ToolName == claudetool.MessageUserName {
			// message_user's text is the agent's reply to the user, drawn
			// from the tool input rather than a text block.
			if stripped, ok := stripMessageUserCitations(msg.Content[i].ToolInput); ok {
				msg.Content[i].ToolInput = stripped
				changed = true
			}
		}
		if msg.Content[i].OpenAIResponsesReasoning != nil {
			msg.Content[i].OpenAIResponsesReasoning = nil
			changed = true
		}
		if msg.Content[i].GeminiServerTool != nil || msg.Content[i].Signature != "" {
			msg.Content[i].GeminiServerTool = nil
			msg.Content[i].Signature = ""
			changed = true
		}
	}
	if !changed {
		return llmData, endOfTurnPtr
	}
	stripped, err := json.Marshal(msg)
	if err != nil {
		return llmData, endOfTurnPtr
	}
	s := string(stripped)
	return &s, endOfTurnPtr
}

// stripMessageUserCitations strips inline citation markers from a
// message_user tool input's text, keeping every other field as is. It
// reports false when there is nothing to change.
func stripMessageUserCitations(input json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return nil, false
	}
	var text string
	if json.Unmarshal(fields["text"], &text) != nil {
		return nil, false
	}
	stripped := llm.StripInlineCitationMarkers(text)
	if stripped == text {
		return nil, false
	}
	b, err := json.Marshal(stripped)
	if err != nil {
		return nil, false
	}
	fields["text"] = b
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, false
	}
	return out, true
}

func extractEndOfTurn(raw string) (bool, bool) {
	var message llm.Message
	if err := json.Unmarshal([]byte(raw), &message); err != nil {
		return false, false
	}
	return message.EndOfTurn, true
}

// calculateContextWindowSize returns the context window usage from the most recent message with non-zero usage.
// Each API call's input tokens represent the full conversation history sent to the model,
// so we only need the last message's tokens (not accumulated across all messages).
// The total input includes regular input tokens plus cached tokens (both read and created).
// Messages without usage data (user messages, tool messages, etc.) are skipped.
//
// Only messages from the latest generation are considered: when a conversation
// starts a new generation (e.g. via /clear), older generations'
// usage no longer reflects what will be sent to the LLM.
func calculateContextWindowSize(messages []APIMessage) uint64 {
	// Determine the latest generation present in the messages.
	var latestGen int64
	for i := range messages {
		if messages[i].Generation > latestGen {
			latestGen = messages[i].Generation
		}
	}
	// Find the last message with non-zero usage data within the latest generation.
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if msg.Generation != latestGen {
			continue
		}
		if msg.UsageData == nil {
			continue
		}
		var usage llm.Usage
		if err := json.Unmarshal([]byte(*msg.UsageData), &usage); err != nil {
			continue
		}
		ctxUsed := usage.ContextWindowUsed()
		if ctxUsed == 0 {
			continue
		}
		// Return total context window used: all input tokens + output tokens
		// This represents the full context that would be sent for the next turn
		return ctxUsed
	}
	return 0
}

// isAgentEndOfTurn checks if a message is an agent or error message with end_of_turn=true.
// This indicates the agent loop has finished processing.
func isAgentEndOfTurn(msg *generated.Message) bool {
	if msg == nil {
		return false
	}
	// Agent and error messages can have end_of_turn
	if msg.Type != string(db.MessageTypeAgent) && msg.Type != string(db.MessageTypeError) {
		return false
	}
	if msg.LlmData == nil {
		return false
	}
	endOfTurn, ok := extractEndOfTurn(*msg.LlmData)
	if !ok {
		return false
	}
	return endOfTurn
}

// calculateContextWindowSizeFromMsg calculates context window usage from a single message.
// Returns 0 if the message has no usage data (e.g., user messages), in which case
// the client should keep its previous context window value.
func calculateContextWindowSizeFromMsg(msg *generated.Message) uint64 {
	if msg == nil || msg.UsageData == nil {
		return 0
	}
	var usage llm.Usage
	if err := json.Unmarshal([]byte(*msg.UsageData), &usage); err != nil {
		return 0
	}
	return usage.ContextWindowUsed()
}

// Server manages the HTTP API and active conversations
type Server struct {
	graphs                    chatGraphCache
	chatSpecificGraphsEnabled atomic.Bool

	htmlBackendLocks      [64]sync.Mutex
	executableRegistryMu  sync.Mutex
	executableRegistryRev uint64
	executableReceiptOnce sync.Once
	executableReceiptKey  [32]byte
	executableReceiptErr  error
	modelProviders        *modelproviders.Manager
	chatGPTPlans          *siwc.Manager
	db                    *db.DB
	llmManager            LLMProvider
	toolSetConfig         claudetool.ToolSetConfig
	activeConversations   map[string]*ConversationManager
	// Serialize fallback delivery with Stop so a late completion cannot
	// restart a parent whose queue was just cleared.
	stoppedParents  map[string]bool         // guarded by mu
	stoppingParents map[string]bool         // guarded by mu; a send during Stop must not reopen the fence
	owedTurnEnds    map[string]*owedTurnEnd // guarded by mu; see announceTurnEnd
	// judgingTurnEnds has, per conversation, the sequence id of the message
	// that ended the turn the model is being asked about (guarded by mu); see
	// turnEndJudged.
	judgingTurnEnds          map[string]int64
	delegatedWaits           map[string]int64 // turn ends with delegated work to settle, guarded by mu
	searchChatMu             sync.Mutex
	mu                       sync.Mutex
	deletingConversations    map[string]bool
	logger                   *slog.Logger
	predictableOnly          bool
	defaultModel             string
	requireHeader            string
	refreshBuiltModels       func(context.Context) ([]models.Built, error)
	modelDiscoveryIncomplete bool
	modelCatalogMu           sync.RWMutex
	modelRefreshMu           sync.Mutex
	refreshModelCatalog      func(context.Context) ([]models.Built, bool, error)
	conversationGroup        singleflight.Group[string, *ConversationManager]
	versionChecker           *VersionChecker
	notifDispatcher          *notifications.Dispatcher
	conversationListStream   *conversationListStream
	conversationListGitCache *conversationListGitCache
	workspace                workspaceState
	conversationVMs          conversationVMState
	secrets                  *secretStore
	baseVMSetupMu            sync.Mutex // serializes starting base VM setup conversations
	customizations           customizationState
	integrationSkills        *integrationSkillCache
	listIntegrations         integrationLister
	// fileListCache memoizes working-directory file listings for the fuzzy
	// file finder (/api/find-files) so a burst of queries lists the tree once.
	fileListCache *fileListCache
	// exeNotifyOnce guards lazy detection of the exe.dev "notify" integration
	// (push notifications). exeNotifyDetected caches the result.
	exeNotifyOnce     sync.Once
	exeNotifyDetected bool
	// exePushed holds the conversations pushed through the notify gateway
	// since their last clear, with the turn end's sequence_id (guarded by
	// mu); see seeTurnEnd.
	exePushed map[string]int64
	// heldTurnEnds holds the turn ends whose pushes wait for a client to see
	// them (guarded by mu); see holdTurnEnd.
	heldTurnEnds map[string]*heldTurnEnd
	// hookClient, if set, sends end-of-turn hooks and push clears instead of
	// http.DefaultClient (see hookHTTPClient).
	hookClient *http.Client
	// streamPub is the server-wide subpub that fans out per-conversation
	// events to every /api/stream2 subscriber. Events are tagged with their
	// ConversationID so clients can route them.
	streamPub  *subpub.SubPub[StreamResponse]
	diskSpace  atomic.Pointer[resourceMonitor]
	memory     atomic.Pointer[resourceMonitor]
	hookHealth *hookHealth
	shutdownCh chan struct{} // Signals background routines to stop
	partylines *partylines

	// resourceRecheckEvery is copied into each resource monitor at init;
	// zero (tests) disables re-checks of active notices.
	resourceRecheckEvery time.Duration
	// channelChatLocks serializes deliveries per chat; see
	// lockChannelChat. Guarded by mu.
	channelChatLocks map[string]*channelChatLock
	// channelClient sends replies and downloads inbound channel attachments.
	channelClient *http.Client
	// channelDebug is the in-memory chat service behind /debug/channels.
	channelDebug channelDebug
	listenPort   int    // TCP port the server is listening on
	socketPath   string // Unix socket the server listens on, or ""
	terminals    *TerminalSessions
	mcp          *mcp.Manager
	exitDelay    time.Duration
	exitProcess  func(int)

	// lastUserActivity is the UnixNano of the UI's last activity heartbeat.
	lastUserActivity  atomic.Int64
	restartPendingNow func() bool
	mediaRun          mediaCommandRunner
	transcriber       recordingTranscriber
	// vocabularyPath is the vocabulary file for transcriptions; see
	// readVocabulary.
	vocabularyPath string
	// loggedReplacements is the version of the dictation replacements
	// last logged.
	loggedReplacements atomic.Value
	transcriptionMu    sync.Mutex
	transcriptionJobs  map[string]transcriptionJob
	liveSessionURL     string
	liveSessionKey     string
	liveSessionClient  *http.Client
	liveCalls          liveCalls
	// reflectionEmoji fetches the VM emoji for the favicon. Tests replace it to
	// cover reflection-present and standalone behavior without ambient metadata.
	reflectionEmoji func(context.Context) string

	// Banner, when non-empty, is shown in a full-width bar at the top of
	// the UI. Useful for marking demo instances so they're not confused
	// with the primary Shelley. Set by `serve --banner`.
	Banner string

	// SocketActivated records that the listener came from systemd socket
	// activation. After an upgrade, such a server exits and lets systemd
	// start the new binary; any other replaces itself in place. Set by
	// `serve -systemd-activation`.
	SocketActivated bool

	// SocketListener, if set, is the CLI's Unix socket, bound by the
	// launcher (systemd socket activation). StartWithListeners serves it in
	// place of binding one, and leaves its file alone on exit: the launcher
	// still owns it, and queues clients there until the next start.
	SocketListener net.Listener

	// hooksDir is the directory searched for user hook scripts
	// (end-of-turn, new-conversation). Defaults to
	// $HOME/.config/shelley/hooks; tests override it to a per-test
	// temp dir to avoid racing on $HOME with other parallel tests
	// that invoke hooks via the server.
	hooksDir string

	// keepRecentTokensOverride overrides the recent-token budget (see
	// keepRecentTokens). Zero means defaultKeepRecentTokens. Tests set it to
	// get a collapsible compact_in_place index without a giant transcript.
	keepRecentTokensOverride int

	// idleCompactionMinTokens overrides the context size below which idle
	// compaction is not worth a turn (see idleCompactionMinTokens). Zero
	// means defaultIdleCompactionMinTokens. Tests set it to 1.
	idleCompactionMinTokens int
	// build identifies this Shelley build; see shelleyBuild.
	build string
	// promptRefreshIdle overrides how long a conversation must sit idle
	// before a turn refreshes its system prompt (see promptRefreshIdle).
	// Zero means defaultPromptRefreshIdle.
	promptRefreshIdle time.Duration
	// idleCompactionMinGrowth overrides how much the compactable part must
	// grow between idle compactions (see idleCompactionMinGrowth). Zero means
	// defaultIdleCompactionMinGrowth. Tests set it to 1.
	idleCompactionMinGrowth int

	// IndexedDB cache encryption master secret — see cache_key.go.
	// Lives on the Server (not a package-global) so tests with
	// independent DBs don't share state.
	cacheMasterSecretMu    sync.Mutex
	cacheMasterSecretCache []byte
}

// NewServer creates a new server instance
func NewServer(database *db.DB, llmManager LLMProvider, toolSetConfig claudetool.ToolSetConfig, logger *slog.Logger, predictableOnly bool, defaultModel, requireHeader string) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	liveURL := liveSessionEndpoint()
	s := &Server{
		build:                 shelleyBuild(version.GetInfo()),
		db:                    database,
		llmManager:            llmManager,
		toolSetConfig:         toolSetConfig,
		activeConversations:   make(map[string]*ConversationManager),
		stoppedParents:        make(map[string]bool),
		stoppingParents:       make(map[string]bool),
		owedTurnEnds:          make(map[string]*owedTurnEnd),
		judgingTurnEnds:       make(map[string]int64),
		delegatedWaits:        make(map[string]int64),
		exePushed:             make(map[string]int64),
		heldTurnEnds:          make(map[string]*heldTurnEnd),
		deletingConversations: make(map[string]bool),
		logger:                logger,
		predictableOnly:       predictableOnly,
		defaultModel:          defaultModel,
		requireHeader:         requireHeader,
		versionChecker:        NewVersionChecker(),
		notifDispatcher:       notifications.NewDispatcher(logger),
		shutdownCh:            make(chan struct{}),
		conversationVMs:       conversationVMState{cleanup: make(chan struct{}, 1), active: make(chan struct{})},
		workspace:             workspaceState{reports: make(chan struct{}, 1)},
		hooksDir:              defaultHooksDir(),
		vocabularyPath:        userVocabularyPath(),
		exitDelay:             500 * time.Millisecond,
		exitProcess:           os.Exit,
		restartPendingNow:     defaultRestartPending,
		mediaRun:              runMediaCommand,
		transcriber:           newOpenAIRecordingTranscriber(llmManager, predictableOnly),
		transcriptionJobs:     make(map[string]transcriptionJob),
		liveSessionURL:        liveURL,
		liveSessionKey:        liveSessionAPIKey(liveURL),
		liveSessionClient:     &http.Client{Timeout: 25 * time.Second},
		channelClient:         &http.Client{Timeout: 30 * time.Second},
		channelChatLocks:      make(map[string]*channelChatLock),
		reflectionEmoji:       cachedReflectionEmoji,
	}
	s.hookHealth = &hookHealth{server: s}
	s.partylines = newPartylines(s)

	s.mcp = mcp.NewManager(database, s.mcpLoginURL)
	s.conversationListStream = newConversationListStream(s)
	s.streamPub = subpub.New[StreamResponse]()
	s.conversationListGitCache = newConversationListGitCache()
	s.fileListCache = newFileListCache()
	s.integrationSkills = newIntegrationSkillCache(logger, currentIntegrationSkillDiscoverer(logger))
	s.listIntegrations = listCurrentIntegrations

	// Persistent terminal sessions live alongside the database so that they
	// survive shelley restarts. In tests DBPath is empty; use a unique dir so
	// concurrent tests don't see each other; keep the name short so socket
	// paths inside it fit macOS's 104-byte limit. TerminalSessions creates it
	// only when a terminal is spawned, so most test servers leave nothing.
	var termDir string
	if DBPath != "" {
		// The child's cwd is the terminal's directory, not ours: every path
		// handed to it (socket, pid and exit files) must be absolute.
		dbDir, err := filepath.Abs(filepath.Dir(DBPath))
		if err != nil {
			panic(fmt.Errorf("resolve db directory: %w", err))
		}
		termDir = filepath.Join(dbDir, "terminals")
	} else {
		termDir = filepath.Join(os.TempDir(), "shelley-terminals-"+rand.Text()[:10])
	}
	ts, terr := NewTerminalSessions(termDir, logger)
	if terr != nil {
		panic(fmt.Errorf("init terminal sessions in %s: %w", termDir, terr))
	}
	s.terminals = ts

	// The secrets key sits beside the database (docs/secrets.md), so a copy
	// of the database alone holds no secret.
	secretsKey := filepath.Join(os.TempDir(), "shelley-secrets-"+rand.Text()[:10], "secrets.key")
	if DBPath != "" {
		secretsKey = filepath.Join(filepath.Dir(DBPath), "secrets.key")
	}
	s.secrets = newSecretStore(database, secretsKey)

	// Any committed write may change the conversation list. Refresh after
	// every Tx commit so SSE clients always see the current state. This is
	// the single source of truth for the patch stream — no caller needs to
	// invoke notifyConversationListChanged for ordinary database writes.
	database.Pool().OnCommit(s.notifyConversationListChanged)
	database.Pool().OnDiskFull(s.onDiskFull)

	// Set up subagent support
	subagentRunner := NewSubagentRunner(s)
	s.toolSetConfig.SubagentRunner = subagentRunner
	s.toolSetConfig.ParentMessenger = subagentRunner
	s.toolSetConfig.DBPath = DBPath
	s.toolSetConfig.BackgroundJobs = backgroundJobs{server: s}
	if database != nil {
		if err := s.featureFlagChanged(context.Background(), FlagChatSpecificGraphs.Name); err != nil {
			logger.Warn("read chat-specific-graphs flag", "error", err)
		}
	}
	s.toolSetConfig.ChatSpecificGraphsEnabled = s.chatSpecificGraphsEnabled.Load
	s.toolSetConfig.MaxSubagentDepth = 1 // Only top-level conversations can spawn subagents
	s.toolSetConfig.Secrets = s.secrets
	s.toolSetConfig.HTMLViewsEnabled = s.htmlViewsEnabled
	s.noteUserActivity()

	return s
}

// SetModelRefresher configures the user-triggered model catalog refresh.
func (s *Server) SetModelRefresher(refresh func(context.Context) ([]models.Built, error)) {
	s.refreshBuiltModels = refresh
}

func (s *Server) SetModelCatalogRefresher(refresh func(context.Context) ([]models.Built, bool, error), incomplete bool) {
	s.refreshModelCatalog = refresh
	s.modelDiscoveryIncomplete = incomplete
}

func (s *Server) modelSnapshot() ([]ModelInfo, bool) {
	s.modelCatalogMu.RLock()
	defer s.modelCatalogMu.RUnlock()
	return s.getModelList(), s.modelDiscoveryIncomplete
}

func (s *Server) SetModelProviderManager(manager *modelproviders.Manager) { s.modelProviders = manager }

func (s *Server) notifyModelsChanged() {
	if s.streamPub != nil {
		s.streamPub.Broadcast(StreamResponse{ModelsChanged: true})
	}
}

// RegisterNotificationChannel adds a backend notification channel to the dispatcher.
func (s *Server) RegisterNotificationChannel(ch notifications.Channel) {
	s.notifDispatcher.Register(ch)
	s.logger.Info("registered notification channel", "channel", ch.Name())
}

// RegisterRoutes registers HTTP routes on the given mux
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	// API routes live on their own mux so the "GET /" UI catch-all below
	// cannot shadow them: a wrong method on an API path gets ServeMux's 405.
	api := http.NewServeMux()
	mux.Handle("/api/", api)
	// API routes - wrap with compression where beneficial
	api.Handle("GET /api/conversations", compressionHandler(http.HandlerFunc(s.handleConversations)))
	api.Handle("GET /api/conversations/snapshot", compressionHandler(http.HandlerFunc(s.handleConversationsSnapshot)))
	api.HandleFunc("POST /api/html/call", s.htmlBackend)
	api.Handle("GET /api/conversations/search", compressionHandler(http.HandlerFunc(s.handleSearchConversations)))
	api.Handle("GET /api/conversations/search/ranked", compressionHandler(http.HandlerFunc(s.handleRankedSearch)))
	api.HandleFunc("POST /api/conversations/search/enhance", s.handleEnhanceSearch)
	api.HandleFunc("GET /api/stream2", s.handleStream)
	api.HandleFunc("POST /api/resources/{kind}/dismiss", s.handleDismissResource)
	api.HandleFunc("POST /api/hooks/end-of-turn/dismiss", s.handleDismissHookHealth)
	api.HandleFunc("POST /api/activity", s.handleActivity)
	api.HandleFunc("GET /api/customizations", s.handleListCustomizations)
	api.HandleFunc("POST /api/conversation/{id}/customization", s.handleReportCustomization)
	api.HandleFunc("POST /api/conversation/{id}/customization/restart", s.handleRestartCustomization)
	api.HandleFunc("POST /api/conversation/{id}/customization/auto-restart/cancel", s.handleCancelAutoRestart)
	api.Handle("GET /api/conversations/archived", compressionHandler(http.HandlerFunc(s.handleArchivedConversations)))
	api.HandleFunc("POST /api/conversations/new", s.handleNewConversation)                   // Small response
	api.HandleFunc("POST /api/conversations/draft", s.handleCreateDraft)                     // Small response
	api.HandleFunc("POST /api/conversations/distill-new-generation", s.handleCompactRequest) // Small response
	s.registerConversationRoutes(api)
	api.Handle("GET /api/conversation-by-slug/", compressionHandler(http.HandlerFunc(s.handleConversationBySlug)))
	api.Handle("GET /api/skills", compressionHandler(http.HandlerFunc(s.handleSkills)))
	api.HandleFunc("GET /api/validate-cwd", s.handleValidateCwd) // Small response
	api.HandleFunc("POST /api/model-costs", s.handleModelCosts)
	api.Handle("GET /api/list-directory", compressionHandler(http.HandlerFunc(s.handleListDirectory)))
	api.Handle("GET /api/find-files", compressionHandler(http.HandlerFunc(s.handleFindFiles)))
	api.HandleFunc("POST /api/create-directory", s.handleCreateDirectory)
	api.Handle("GET /api/git/repos", compressionHandler(http.HandlerFunc(s.handleGitRepos)))
	api.Handle("GET /api/git/diffs", compressionHandler(http.HandlerFunc(s.handleGitDiffs)))
	api.Handle("GET /api/git/highlights", compressionHandler(http.HandlerFunc(s.handleGitHighlights)))
	api.HandleFunc("GET /api/git/checkouts", s.handleRecentCheckouts)
	api.Handle("GET /api/chat-graph", compressionHandler(http.HandlerFunc(s.handleChatGraph)))
	api.Handle("POST /api/chat-graph", compressionHandler(http.HandlerFunc(s.handleChatGraph)))
	api.Handle("GET /api/git/graph", compressionHandler(http.HandlerFunc(s.handleGitGraph)))
	api.Handle("GET /api/git/commit-detail", compressionHandler(http.HandlerFunc(s.handleGitCommitDetail)))
	api.Handle("GET /api/git/diffs/", compressionHandler(http.HandlerFunc(s.handleGitDiffFiles)))
	api.Handle("GET /api/git/file-diff/", compressionHandler(http.HandlerFunc(s.handleGitFileDiff)))
	api.Handle("GET /api/git/commit-messages", compressionHandler(http.HandlerFunc(s.handleGitCommitMessages)))
	api.HandleFunc("POST /api/git/amend-message", s.handleGitAmendMessage)
	api.HandleFunc("POST /api/git/create-worktree", s.handleGitCreateWorktree)                                     // Small response
	api.HandleFunc("POST /api/upload/raw", s.handleUploadRaw)                                                      // Raw binary uploads
	api.HandleFunc("GET /api/upload/raw", s.handleUploadRawProbe)                                                  // Capability probe
	api.HandleFunc("POST /api/upload", s.handleUpload)                                                             // Multipart binary uploads
	api.HandleFunc("GET /api/read", s.handleRead)                                                                  // Serves images from disk
	api.HandleFunc("GET /api/message/{message_id}/image/{content_index}/{toolresult_index}", s.handleMessageImage) // Serves images from DB
	api.HandleFunc("GET /api/message/{message_id}/file", s.handleMessageFile)                                      // Serves local images referenced in message markdown
	api.HandleFunc("GET /api/download", s.handleDownload)                                                          // Downloads any file by absolute path
	api.HandleFunc("GET /api/message/{message_id}/download", s.handleMessageDownload)                              // Downloads files linked as sandbox:<path> in message markdown
	api.HandleFunc("GET /api/message/{message_id}/attachment", s.handleMessageAttachment)                          // Serves files sent with message_user
	api.HandleFunc("POST /api/write-file", s.handleWriteFile)                                                      // Small response
	api.Handle("GET /api/read-file", compressionHandler(http.HandlerFunc(s.handleReadFile)))                       // Reads arbitrary text files as JSON
	api.HandleFunc("GET /api/user-agents-md", s.handleUserAgentsMd)                                                // Small response
	api.HandleFunc("GET /api/exec-ws", s.handleExecWS)                                                             // Websocket for shell commands
	api.HandleFunc("GET /api/terminals", s.handleTerminalsList)                                                    // List persistent terminal sessions
	api.HandleFunc("DELETE /api/terminals/{id}", s.handleTerminalDelete)
	api.HandleFunc("POST /api/terminals/{id}/kill", s.handleTerminalDelete)
	api.HandleFunc("PUT /api/terminals/{id}/scope", s.handleTerminalScope) // Move a terminal between conversation-local and global

	// Custom models API
	api.HandleFunc("GET /api/custom-models", s.handleListModels)
	api.HandleFunc("POST /api/custom-models", s.handleCreateModel)
	api.HandleFunc("GET /api/custom-models/{id}", func(w http.ResponseWriter, r *http.Request) { s.handleGetModel(w, r, r.PathValue("id")) })
	api.HandleFunc("PUT /api/custom-models/{id}", func(w http.ResponseWriter, r *http.Request) { s.handleUpdateModel(w, r, r.PathValue("id")) })
	api.HandleFunc("DELETE /api/custom-models/{id}", func(w http.ResponseWriter, r *http.Request) { s.handleDeleteModel(w, r, r.PathValue("id")) })
	api.HandleFunc("POST /api/custom-models/{id}/duplicate", func(w http.ResponseWriter, r *http.Request) { s.handleDuplicateModel(w, r, r.PathValue("id")) })
	api.HandleFunc("POST /api/custom-models-test", s.handleTestModel)

	api.HandleFunc("GET /api/model-providers", s.handleListModelProviders)
	api.HandleFunc("GET /api/chatgpt/accounts", s.handleListChatGPTAccounts)
	api.HandleFunc("POST /api/chatgpt/sign-in", s.handleStartChatGPTSignIn)
	api.HandleFunc("GET /api/chatgpt/sign-in/{id}", s.handleChatGPTSignInStatus)
	api.HandleFunc("POST /api/chatgpt/sign-in/complete", s.handleCompleteChatGPTSignIn)
	api.HandleFunc("POST /api/chatgpt/accounts/{id}/sign-out", s.handleSignOutChatGPTAccount)
	api.HandleFunc("POST /api/model-providers", s.handleCreateModelProvider)
	api.HandleFunc("POST /api/model-providers/check", s.handleCheckModelProvider)
	api.HandleFunc("POST /api/model-providers/{id}/check", s.handleCheckModelProvider)
	api.HandleFunc("PUT /api/model-providers/{id}", s.handleUpdateModelProvider)
	api.HandleFunc("DELETE /api/model-providers/{id}", s.handleDeleteModelProvider)
	api.HandleFunc("POST /api/model-providers/{id}/refresh", s.handleRefreshModelProvider)

	s.registerMCPRoutes(api, mux)
	s.registerProfileRoutes(api)
	s.registerLivePreferenceRoutes(api)
	s.registerWorkspaceRoutes(api)
	s.registerSecretRoutes(api)
	s.registerPartylineRoutes(api)

	// Notification channels API
	api.HandleFunc("GET /api/notification-channels", s.handleListNotificationChannels)
	api.HandleFunc("POST /api/notification-channels", s.handleCreateNotificationChannel)
	api.HandleFunc("GET /api/notification-channels/{id}", func(w http.ResponseWriter, r *http.Request) { s.handleGetNotificationChannel(w, r, r.PathValue("id")) })
	api.HandleFunc("PUT /api/notification-channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.handleUpdateNotificationChannel(w, r, r.PathValue("id"))
	})
	api.HandleFunc("DELETE /api/notification-channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.handleDeleteNotificationChannel(w, r, r.PathValue("id"))
	})
	api.HandleFunc("POST /api/notification-channels/{id}/test", func(w http.ResponseWriter, r *http.Request) { s.handleTestNotificationChannel(w, r, r.PathValue("id")) })
	api.HandleFunc("GET /api/notification-channel-types", s.handleNotificationChannelTypes)
	api.HandleFunc("GET /api/integrations", handleIntegrations)
	api.HandleFunc("POST /api/integrations/notify/test", s.handleTestExeNotify)
	api.HandleFunc("POST /api/integrations/slack/test", s.handleTestSlack)

	// Models API (dynamic list refresh)
	api.Handle("POST /api/models/refresh", compressionHandler(http.HandlerFunc(s.handleModelRefresh)))
	api.HandleFunc("POST /api/model-upgrade/dismiss", s.handleDismissModelUpgrade)
	api.HandleFunc("POST /api/model-upgrade/apply-all", s.handleUpgradeAllModels)
	api.HandleFunc("POST /api/model-upgrade/prompt-dismissed", s.handleDismissUpgradePrompt)
	api.Handle("GET /api/models", compressionHandler(http.HandlerFunc(s.handleModels)))
	api.HandleFunc("GET /api/tools", s.handleTools)

	// The origins whose pages may frame Shelley, as the Edit with Shelley
	// snippet (embed/edit-with-shelley.html) does.
	api.HandleFunc("GET /api/embed-origins", s.writeEmbedOrigins)
	api.HandleFunc("POST /api/embed-origins", s.handleAddEmbedOrigin)
	api.HandleFunc("DELETE /api/embed-origins", s.handleDeleteEmbedOrigin)

	// Defaults: a key-value store clients keep their settings in.
	api.HandleFunc("GET /api/defaults", s.handleListDefaults)
	api.HandleFunc("GET /api/defaults/{key}", s.handleGetDefault)
	api.HandleFunc("POST /api/defaults/{key}", s.handlePostDefault)
	api.HandleFunc("DELETE /api/defaults/{key}", s.handleDeleteDefault)

	// Version endpoints
	mux.HandleFunc("GET /version", s.handleVersion)
	mux.HandleFunc("GET /version-check", s.handleVersionCheck)
	mux.HandleFunc("GET /version-changelog", s.handleVersionChangelog)
	mux.HandleFunc("POST /upgrade", s.handleUpgrade)
	mux.HandleFunc("POST /upgrade-headless-shell", s.handleUpgradeHeadlessShell)
	mux.HandleFunc("POST /exit", s.handleExit)
	api.HandleFunc("GET /api/favicon-emoji", s.handleGetFaviconEmoji)
	api.HandleFunc("PUT /api/favicon-emoji", s.handleSetFaviconEmoji)
	mux.HandleFunc("GET /settings", s.handleGetSettings)
	mux.HandleFunc("POST /settings", s.handleSetSetting)
	mux.HandleFunc("GET /feature-flags", s.handleGetFeatureFlags)
	mux.HandleFunc("POST /feature-flags", s.handleSetFeatureFlag)
	mux.HandleFunc("DELETE /feature-flags", s.handleDeleteFeatureFlag)

	// IndexedDB cache encryption: hand out a per-browser AES-GCM key
	// derived from a server master secret + per-browser session cookie.
	api.HandleFunc("GET /api/cache-key", s.handleCacheKey)
	api.HandleFunc("POST /api/cache-session/clear", s.handleCacheSessionClear)

	// Debug endpoints. List new pages in debug/index.html.
	mux.Handle("GET /debug/", http.FileServerFS(debugAssets))
	mux.HandleFunc("GET /debug/conversation-stream", s.handleDebugConversationStreamPage)
	mux.HandleFunc("GET /debug/conversation-stream/history", s.handleDebugConversationStreamHistory)
	mux.HandleFunc("GET /debug/stylebook", s.handleDebugStylebook)
	mux.HandleFunc("GET /debug/loremipsum", s.handleDebugLoremIpsum)
	mux.HandleFunc("POST /debug/loremipsum", s.handleDebugLoremIpsum)
	mux.HandleFunc("GET /debug/histograms", s.handleDebugHistograms)
	api.HandleFunc("GET /api/debug/llm/exchanges", s.handleDebugLLMList)
	api.Handle("GET /api/debug/llm/exchanges/{id}", compressionHandler(http.HandlerFunc(s.handleDebugLLMGet)))
	mux.HandleFunc("POST /debug/channels/gateway/{chat}/{token}/{action}", s.handleDebugChannelGateway)
	mux.HandleFunc("DELETE /debug/channels/gateway/{chat}/{token}/{action}", s.handleDebugChannelGateway)
	api.HandleFunc("GET /api/debug/channels", s.handleDebugChannelsList)
	api.HandleFunc("POST /api/debug/channels/{chat}/receive", s.handleDebugChannelReceive)
	api.HandleFunc("POST /api/debug/channels/{chat}/send", s.handleDebugChannelSend)
	api.HandleFunc("POST /api/debug/channels/{chat}/refuse", s.handleDebugChannelRefuse)

	// Channels: external chats bound to conversations.
	api.HandleFunc("POST /api/channels/messages", s.handleChannelMessage)
	api.HandleFunc("POST /api/channels/slack", s.handleSlackEvent)

	// pprof endpoints
	mux.HandleFunc("GET /debug/pprof/", pprof.Index)
	mux.HandleFunc("GET /debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("GET /debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("GET /debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("GET /debug/pprof/trace", pprof.Trace)

	// Serve embedded UI assets
	mux.Handle("/", s.staticHandler(ui.Assets()))
}

// handleValidateCwd validates that a path exists and is a directory
func (s *Server) handleValidateCwd(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"valid": false,
			"error": "path is required",
		})
		return
	}

	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"valid": false,
				"error": "directory does not exist",
			})
		} else {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"valid": false,
				"error": err.Error(),
			})
		}
		return
	}

	if !info.IsDir() {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"valid": false,
			"error": "path is not a directory",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"valid": true,
	})
}

// DirectoryEntry represents a single directory entry for the directory picker
type DirectoryEntry struct {
	Name           string `json:"name"`
	IsDir          bool   `json:"is_dir"`
	GitHeadSubject string `json:"git_head_subject,omitempty"`
}

// ListDirectoryResponse is the response from the list-directory endpoint
type ListDirectoryResponse struct {
	Path           string           `json:"path"`
	Parent         string           `json:"parent"`
	Entries        []DirectoryEntry `json:"entries"`
	GitHeadSubject string           `json:"git_head_subject,omitempty"`
	// GitRepoRoot is the toplevel of the worktree containing Path (if any).
	// For a path inside a worktree, this is the worktree's root directory.
	GitRepoRoot string `json:"git_repo_root,omitempty"`
	// GitWorktreeRoot is the main repository root, set only when GitRepoRoot
	// is a linked worktree (different from the main repo).
	GitWorktreeRoot string `json:"git_worktree_root,omitempty"`
	// Error is a problem with the path the user can fix.
	Error string `json:"error,omitempty"`
}

// handleListDirectory lists the contents of a directory for the directory picker
func (s *Server) handleListDirectory(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	executablesOnly := r.URL.Query().Get("executables_only") == "true"
	m, err := s.requestMachine(r)
	if err != nil {
		machineError(w, err)
		return
	}
	if m.vm != nil {
		if executablesOnly {
			http.Error(w, "executable browsing is only available on the host", http.StatusBadRequest)
			return
		}
		response, err := m.listDirectory(path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	if path == "" {
		// Default to home directory or root
		homeDir, err := os.UserHomeDir()
		if err != nil {
			path = "/"
		} else {
			path = homeDir
		}
	}

	// Clean and resolve the path
	path = filepath.Clean(path)

	// Verify path exists and is a directory
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": "directory does not exist",
			})
		} else if os.IsPermission(err) {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": "permission denied",
			})
		} else {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": err.Error(),
			})
		}
		return
	}

	if !info.IsDir() {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"error": "path is not a directory",
		})
		return
	}

	// Read directory contents
	dirEntries, err := os.ReadDir(path)
	if err != nil {
		if os.IsPermission(err) {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": "permission denied",
			})
		} else {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": err.Error(),
			})
		}
		return
	}

	// Build response with only directories (for directory picker)
	var entries []DirectoryEntry
	for _, entry := range dirEntries {
		if executablesOnly {
			entryPath := filepath.Join(path, entry.Name())
			info, err := os.Stat(entryPath)
			if err != nil {
				continue
			}
			if info.IsDir() {
				entries = append(entries, DirectoryEntry{Name: entry.Name(), IsDir: true})
			} else if info.Mode().IsRegular() && syscall.Access(entryPath, 1) == nil {
				entries = append(entries, DirectoryEntry{Name: entry.Name()})
			}
		} else if entry.IsDir() {
			entries = append(entries, DirectoryEntry{Name: entry.Name(), IsDir: true})
		}
	}

	// Check which entries are git repo roots and fetch their HEAD subjects.
	// Each check execs git, so run them concurrently (bounded): serially, a
	// directory full of repos (e.g. a worktree farm in $HOME) took multiple
	// seconds to list.
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i := range entries {
		if !entries[i].IsDir {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			entryPath := filepath.Join(path, entries[i].Name)
			if isGitRepo(entryPath) {
				if subject := getGitHeadSubject(entryPath); subject != "" {
					entries[i].GitHeadSubject = subject
				}
			}
		}()
	}
	wg.Wait()

	sortDirectoryEntries(entries)

	// Calculate parent directory
	parent := filepath.Dir(path)
	if parent == path {
		// At root, no parent
		parent = ""
	}

	response := ListDirectoryResponse{
		Path:    path,
		Parent:  parent,
		Entries: entries,
	}

	// Discover git info for the displayed path. Works for any path inside a
	// repo, not just the repo root itself.
	if repoRoot, err := getGitRoot(path); err == nil && repoRoot != "" {
		response.GitRepoRoot = repoRoot
		response.GitHeadSubject = getGitHeadSubject(repoRoot)
		if main := getGitWorktreeRoot(repoRoot); main != "" {
			response.GitWorktreeRoot = main
		}
	}

	writeJSON(w, http.StatusOK, response)
}

// sortDirectoryEntries sorts entries non-hidden first, then hidden (.*),
// alphabetically within each group.
func sortDirectoryEntries(entries []DirectoryEntry) {
	sort.Slice(entries, func(i, j int) bool {
		iHidden := strings.HasPrefix(entries[i].Name, ".")
		jHidden := strings.HasPrefix(entries[j].Name, ".")
		if iHidden != jHidden {
			return !iHidden // non-hidden comes first
		}
		return entries[i].Name < entries[j].Name
	})
}

// isGitRepo checks if the given path is a git repository root.
// Returns true for both regular repos (.git directory) and worktrees (.git file with gitdir:).
func isGitRepo(dirPath string) bool {
	gitPath := filepath.Join(dirPath, ".git")
	fi, err := os.Stat(gitPath)
	if err != nil {
		return false
	}
	if fi.IsDir() {
		return true // regular .git directory
	}
	if fi.Mode().IsRegular() {
		// Check if it's a worktree .git file
		content, err := os.ReadFile(gitPath)
		if err == nil && strings.HasPrefix(string(content), "gitdir:") {
			return true
		}
	}
	return false
}

// getGitHeadSubject returns the subject line of HEAD commit for a git repository.
// Returns empty string if unable to get the subject.
func getGitHeadSubject(repoPath string) string {
	cmd := exec.Command("git", "log", "-1", "--format=%s")
	cmd.Dir = repoPath
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// getGitWorktreeRoot returns the main repository root if the given path is
// a git worktree (not the main repo itself). Returns "" otherwise.
func getGitWorktreeRoot(repoPath string) string {
	// Get the worktree's git dir and the common (main repo) git dir
	cmd := exec.Command("git", "rev-parse", "--git-dir", "--git-common-dir")
	cmd.Dir = repoPath
	output, err := cmd.Output()
	if err != nil {
		return ""
	}
	lines := strings.SplitN(strings.TrimSpace(string(output)), "\n", 2)
	if len(lines) != 2 {
		return ""
	}
	gitDir := lines[0]
	commonDir := lines[1]

	// Resolve relative paths
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoPath, gitDir)
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(repoPath, commonDir)
	}
	gitDir = filepath.Clean(gitDir)
	commonDir = filepath.Clean(commonDir)

	// If they're the same, this is the main repo, not a worktree
	if gitDir == commonDir {
		return ""
	}

	// The main repo root is the parent of the common .git dir
	return filepath.Dir(commonDir)
}

// handleCreateDirectory creates a new directory
func (s *Server) handleCreateDirectory(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"error": "invalid request body",
		})
		return
	}

	if req.Path == "" {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"error": "path is required",
		})
		return
	}

	m, err := s.requestMachine(r)
	if err != nil {
		machineError(w, err)
		return
	}
	if m.vm != nil {
		problem, err := m.mkdir(req.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if problem != "" {
			writeJSON(w, http.StatusOK, map[string]string{"error": problem})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"path": m.clean(req.Path)})
		return
	}

	// Clean the path
	path := filepath.Clean(req.Path)

	// Check if path already exists
	if _, err := os.Stat(path); err == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"error": "path already exists",
		})
		return
	}

	// Verify parent directory exists
	parentDir := filepath.Dir(path)
	if _, err := os.Stat(parentDir); os.IsNotExist(err) {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"error": "parent directory does not exist",
		})
		return
	}

	// Create the directory (only the final directory, not parents)
	if err := os.Mkdir(path, 0o755); err != nil {
		if os.IsPermission(err) {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": "permission denied",
			})
		} else {
			writeJSON(w, http.StatusOK, map[string]interface{}{
				"error": err.Error(),
			})
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"path": path,
	})
}

// getOrCreateConversationManager gets an existing conversation manager or creates a new one.
func (s *Server) getOrCreateConversationManager(ctx context.Context, conversationID, userEmail string) (*ConversationManager, error) {
	manager, err, _ := s.conversationGroup.Do(conversationID, func() (*ConversationManager, error) {
		s.mu.Lock()
		if s.deletingConversations[conversationID] {
			s.mu.Unlock()
			return nil, errConversationDeleting
		}
		if manager, exists := s.activeConversations[conversationID]; exists {
			s.mu.Unlock()
			manager.Touch()
			return manager, nil
		}
		s.mu.Unlock()

		// The row decides the manager's role, so every entry point builds
		// the same manager for a conversation.
		conversation, err := s.db.GetConversationByID(ctx, conversationID)
		if err != nil {
			return nil, err
		}
		role := conversationRoleOf(*conversation)
		btwIdentity, _ := db.ManagedBtwReaderIdentity(*conversation)
		parentDeleting := func() bool {
			return role == roleBtwReader && s.deletingConversations[btwIdentity.ParentConversationID]
		}
		s.mu.Lock()
		deleting := parentDeleting()
		s.mu.Unlock()
		if deleting {
			return nil, errConversationDeleting
		}

		recordMessage := func(ctx context.Context, message llm.Message, messageID string, usage llm.Usage, otherUsage []llm.PurposedUsage) error {
			var afterInsert func(context.Context, *generated.Queries) error
			if role == roleSubagent && message.Role == llm.MessageRoleAssistant && message.EndOfTurn &&
				message.ErrorType == llm.ErrorTypeNone && !message.ExcludedFromContext && messageText(message) != operationCancelledText {
				busy, err := s.hasActiveDelegatedWork(ctx, conversationID)
				if err != nil {
					s.logger.Error("Failed to check delegated work", "conversationID", conversationID, "error", err)
				} else if !busy {
					afterInsert = func(ctx context.Context, q *generated.Queries) error {
						if err := s.queueUnreportedTurnNudge(ctx, q, conversationID); err != nil {
							s.logger.Error("Failed to queue subagent nudge", "conversationID", conversationID, "error", err)
						}
						return nil
					}
				}
			}
			// The parent hears of the error from its queue: the child must not
			// wait on the parent's loop, which may be waiting on the child.
			var noticed string
			if role == roleSubagent && message.Role == llm.MessageRoleAssistant && message.EndOfTurn && message.ErrorType != llm.ErrorTypeNone {
				afterInsert = func(ctx context.Context, q *generated.Queries) error {
					var err error
					if noticed, err = s.queueSubagentErrorNotice(ctx, q, conversationID, messageText(message)); err != nil {
						s.logger.Error("Failed to tell parent about subagent error", "conversationID", conversationID, "error", err)
					}
					return nil
				}
			}
			if err := s.recordMessageWith(ctx, conversationID, message, messageID, usage, otherUsage, afterInsert); err != nil {
				return err
			}
			if noticed != "" {
				go s.wakeParent(ctx, noticed)
			}
			// Tool results follow the work that fills disks and memory.
			s.refreshResources(context.WithoutCancel(ctx))
			return nil
		}
		recordTurnStart := func(ctx context.Context, message llm.Message, usage llm.Usage, otherUsage []llm.PurposedUsage) (*generated.Message, error) {
			return s.recordTurnStartMessage(ctx, conversationID, message, usage, otherUsage)
		}
		onStateChange := func(state ConversationState) { s.publishConversationState(state) }

		// A VM conversation, subagents included, works on the VM, with a
		// scratch directory here: bash, patch and change_dir target either.
		vm, scratch, err := s.conversationVMTools(ctx, conversation)
		if err != nil {
			return nil, err
		}
		config := s.toolSetConfig
		config.VM = vm
		config.HostDir = scratch
		config.CommandEnv = func(ctx context.Context) ([]string, error) {
			identity, err := s.db.ConversationCommitIdentity(ctx, conversationID)
			return identity.Environ(), err
		}
		if role != roleTopLevel {
			// Only top-level conversations can spawn subagents.
			config.SubagentDepth++
		}
		if role != roleSubagent {
			config.ParentMessenger = nil
		}
		manager := NewConversationManager(s, conversationID, s.db, s.logger, config, s.integrationSkills, s.listIntegrations, recordMessage, recordTurnStart, onStateChange, s.streamPub)
		if snapshots, ok := s.llmManager.(interface {
			GetServiceSnapshot(string) (llm.Service, string, uint64, error)
		}); ok {
			manager.resolveModelService = snapshots.GetServiceSnapshot
		}
		manager.role = role
		if role == roleTopLevel {
			manager.profileMention = s.profileMention
			manager.profileModelService = s.llmManager.GetService
		}
		manager.onTurnStartRejected = func() { go manager.drainPendingMessages() }
		manager.recordDrainedQueued = func(ctx context.Context, qm db.QueuedMessage, messages []llm.Message) (int64, error) {
			return s.recordDrainedQueuedMessages(ctx, conversationID, qm, messages)
		}
		manager.userEmail = userEmail
		manager.serverPort = s.listenPort
		manager.serverSocket = s.socketPath
		manager.keepRecentTokens = s.keepRecentTokens()
		manager.idleCompactionMinTokens = s.idleCompactionMinTokensOrDefault()
		manager.idleCompactionMinGrowth = cmp.Or(s.idleCompactionMinGrowth, defaultIdleCompactionMinGrowth)
		switch role {
		case roleTopLevel:
			manager.decorateService = func(service llm.Service) (llm.Service, error) {
				if vm != nil {
					return &workspaceService{Service: service, server: s, conversationID: conversationID, vm: true}, nil
				}
				return s.projectService(conversationID, service)
			}
		case roleSubagent:
			if vm != nil {
				manager.decorateService = func(service llm.Service) (llm.Service, error) {
					return &workspaceService{Service: service, server: s, conversationID: conversationID, vm: true}, nil
				}
			}

		case roleBtwReader:
			manager.decorateService = func(service llm.Service) (llm.Service, error) {
				return newBtwService(context.Background(), s.logger, s.db, btwIdentity.ParentConversationID, btwIdentity.ParentPointer, btwReaderParentHistoryLimit, service)
			}
		}
		// Hydrate runs DB transactions, which fire OnCommit hooks. Those hooks
		// (e.g. notify on the conversation list patch stream) acquire s.mu, so
		// we must not hold it here.
		if err := manager.Hydrate(ctx); err != nil {
			return nil, err
		}

		s.mu.Lock()
		if s.deletingConversations[conversationID] || parentDeleting() {
			s.mu.Unlock()
			manager.stopLoop()
			return nil, errConversationDeleting
		}
		if existing, ok := s.activeConversations[conversationID]; ok {
			s.mu.Unlock()
			existing.Touch()
			return existing, nil
		}
		s.activeConversations[conversationID] = manager
		s.mu.Unlock()
		return manager, nil
	})
	if err != nil {
		return nil, err
	}
	return manager, nil
}

// ExtractDisplayData extracts display data from message content for storage
func ExtractDisplayData(message llm.Message) interface{} {
	// Build a map of tool_use_id to tool_name for lookups
	toolNameMap := make(map[string]string)
	for _, content := range message.Content {
		if content.Type == llm.ContentTypeToolUse {
			toolNameMap[content.ID] = content.ToolName
		}
	}

	var displayData []any
	for _, content := range message.Content {
		if content.Type == llm.ContentTypeToolResult && content.Display != nil {
			// Include tool name if we can find it
			toolName := toolNameMap[content.ToolUseID]
			displayData = append(displayData, map[string]any{
				"tool_use_id": content.ToolUseID,
				"tool_name":   toolName,
				"display":     content.Display,
			})
		}
	}

	if len(displayData) > 0 {
		return displayData
	}
	return nil
}

// buildCreateMessageParams converts an llm.Message into the DB insert params,
// applying the same message-type detection, display-data extraction, error
// user_data stamping, and end-of-turn agent-done folding that recordMessage
// uses. Shared by recordMessage and recordMessages.
func (s *Server) buildCreateMessageParams(conversationID string, message llm.Message, usage llm.Usage, otherUsage []llm.PurposedUsage, userData ...interface{}) (db.CreateMessageParams, error) {
	// Log message based on role
	if message.Role == llm.MessageRoleUser {
		s.logger.Info("User message", "conversation_id", conversationID, "content_items", len(message.Content))
	} else if message.Role == llm.MessageRoleAssistant {
		s.logger.Info("Agent message", "conversation_id", conversationID, "content_items", len(message.Content), "end_of_turn", message.EndOfTurn)
	}

	messageType, err := s.getMessageType(message)
	if err != nil {
		return db.CreateMessageParams{}, fmt.Errorf("failed to determine message type: %w", err)
	}

	var ud interface{}
	if len(userData) > 0 {
		ud = userData[0]
	}
	// Stamp the error type + retryable flag into user_data for error messages
	// so the UI can decide which affordance to show (Retry button for retryable
	// llm_request errors; the model-picker continue action for refusals)
	// without parsing llm_data.
	if message.ErrorType != llm.ErrorTypeNone && ud == nil {
		udMap := map[string]any{
			"error_type": string(message.ErrorType),
			"retryable":  message.ErrorRetryable,
		}
		// Surface the provider's structured refusal reason so the UI can show the
		// user WHY the model declined (Anthropic's stop_details).
		if message.RefusalCategory != "" {
			udMap["refusal_category"] = message.RefusalCategory
		}
		if message.RefusalExplanation != "" {
			udMap["refusal_explanation"] = message.RefusalExplanation
		}
		if message.RefusalModel != "" {
			udMap["refusal_model"] = message.RefusalModel
		}
		ud = udMap
	}
	// End-of-turn agent and error messages mean the agent has finished. Fold
	// the agent_working=false flip into the message-INSERT Tx so a single
	// OnCommit hook emits one list-patch carrying both, instead of two
	// patches where the first carries the stale pre-flip working=true row
	// snapshot — that was the scroll-behavior e2e tests' "agent-thinking
	// stays visible" flake. Mirror of AcceptUserMessage's SetAgentWorking(true)-
	// before-recordMessage ordering on the Send side.
	markAgentDone := (messageType == db.MessageTypeAgent || messageType == db.MessageTypeError) && message.EndOfTurn
	params := db.CreateMessageParams{
		ConversationID:      conversationID,
		Type:                messageType,
		LLMData:             message,
		UserData:            ud,
		UsageData:           usage,
		LLMAPIURL:           usage.URL,
		ModelName:           usage.Model,
		DisplayData:         ExtractDisplayData(message),
		ExcludedFromContext: message.ExcludedFromContext,
		MarkAgentDone:       markAgentDone,
	}
	if len(otherUsage) > 0 {
		params.OtherUsageData = otherUsage
	}
	return params, nil
}

// recordMessage records a new message to the database and also notifies subscribers
func (s *Server) recordMessage(ctx context.Context, conversationID string, message llm.Message, messageID string, usage llm.Usage, otherUsage []llm.PurposedUsage) error {
	return s.recordMessageWith(ctx, conversationID, message, messageID, usage, otherUsage, nil)
}

func (s *Server) recordMessageWith(ctx context.Context, conversationID string, message llm.Message, messageID string, usage llm.Usage, otherUsage []llm.PurposedUsage, afterInsert func(context.Context, *generated.Queries) error) error {
	message = s.freezePhraseLinks(ctx, conversationID, message)
	params, err := s.buildCreateMessageParams(conversationID, message, usage, otherUsage)
	if err != nil {
		return err
	}
	// A model reply keeps the id its stream deltas announced.
	params.MessageID = messageID
	params.AfterInsert = afterInsert
	_, err = s.insertMessages(ctx, conversationID, []db.CreateMessageParams{params})
	if err != nil {
		return err
	}
	return nil
}

// insertMessages is the one way recorded rows enter a conversation. It writes
// params in a single transaction (one commit hook, one list recompute, and a
// timestamp bump), then syncs the active manager and publishes the rows to
// subscribers. A row that starts or ends a turn already wrote agent_working in
// that transaction via MarkAgentStart or MarkAgentDone, so the manager syncs
// its in-memory flag without writing it again.
func (s *Server) insertMessages(ctx context.Context, conversationID string, params []db.CreateMessageParams) ([]generated.Message, error) {
	created, err := s.db.CreateMessages(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("failed to create messages: %w", err)
	}
	s.mu.Lock()
	mgr := s.activeConversations[conversationID]
	s.mu.Unlock()
	turnStarts := slices.ContainsFunc(params, func(p db.CreateMessageParams) bool { return p.MarkAgentStart })
	if mgr != nil && turnStarts {
		mgr.syncAgentWorking(true)
	}
	if turnStarts {
		// The conversation moved on, by its user's hand or by itself: a
		// push for its last turn end is stale. After the turn end stopped
		// being owed, so its pushes are held by now or never will be.
		s.seeTurnEnd(conversationID, math.MaxInt64)
	}
	newMsgs := created
	if mgr != nil {
		if end := slices.IndexFunc(params, func(p db.CreateMessageParams) bool { return p.MarkAgentDone }); end >= 0 {
			// Only an actual successful turn arms the idle timer. Compaction
			// carries old end-of-turn rows through this same insertion path.
			i := slices.IndexFunc(params, func(p db.CreateMessageParams) bool {
				return p.MarkAgentDone && p.Type == db.MessageTypeAgent
			})
			if i >= 0 {
				// Its announcement waits for the verdict the idle work asks
				// for.
				s.mu.Lock()
				s.judgingTurnEnds[conversationID] = created[i].SequenceID
				s.mu.Unlock()
			} else if params[end].Type == db.MessageTypeError {
				// A failed automated turn doesn't resolve an unanswered blocker.
				carryCtx := context.WithoutCancel(ctx)
				seq := created[end].SequenceID
				details, err := s.db.PreviousInput(carryCtx, conversationID, seq)
				if err == nil && details != nil {
					var marker *generated.Message
					marker, err = s.db.RecordTurnEndReply(carryCtx, conversationID, seq, db.TurnEndReply{WaitDetails: details})
					if err == nil {
						newMsgs = append(newMsgs, *marker)
					}
				}
				if err != nil {
					s.logger.Error("Failed to carry input after turn error", "conversationID", conversationID, "error", err)
				}
			}
			mgr.syncAgentWorking(false)
			if i >= 0 && !mgr.scheduleIdleWork(created[i].SequenceID) {
				s.turnEndJudged(conversationID, created[i].SequenceID, "")
			}
		}
		mgr.Touch()
	}
	// WithoutCancel: the request may end before subscribers are told.
	go s.notifySubscribers(context.WithoutCancel(ctx), conversationID, newMsgs...)
	return created, nil
}

// recordDrainedQueuedMessages records a queued item at drain time as real,
// immutable rows AND removes it from the conversation's queued_messages array
// in the SAME Tx (via CreateMessageParams.RemoveQueuedID). If the Tx aborts,
// neither the rows nor the array change persists, so the item cannot be fed
// twice. That Tx also marks the agent working, as recordTurnStartMessage does,
// so the conversation never reads as idle with nothing queued while the item
// waits for its answer. The first row removes the queued entry; the last row
// carries the user provenance captured at queue time (drain runs on a
// background context). Synthetic transcription audit rows stay unattributed. Returns
// the user row's sequence ID for rendering its external wrapper to the LLM.
func (s *Server) recordDrainedQueuedMessages(ctx context.Context, conversationID string, qm db.QueuedMessage, messages []llm.Message) (int64, error) {
	paramsList := make([]db.CreateMessageParams, 0, len(messages))
	for i, message := range messages {
		var userDataArgs []interface{}
		if i == len(messages)-1 && len(qm.UserData) > 0 {
			userDataArgs = append(userDataArgs, qm.UserData)
		}
		params, err := s.buildCreateMessageParams(conversationID, message, llm.Usage{}, nil, userDataArgs...)
		if err != nil {
			return 0, err
		}
		if i == 0 {
			params.RemoveQueuedID = qm.ID
			params.MarkAgentStart = true
		}
		if i == len(messages)-1 {
			params.UserEmail = qm.UserEmail
			params.ExternalMessageID = qm.ExternalMessageID
			params.ReplyID = qm.ReplyID
		}
		paramsList = append(paramsList, params)
	}
	created, err := s.insertMessages(ctx, conversationID, paramsList)
	if err != nil {
		return 0, err
	}
	return created[len(created)-1].SequenceID, nil
}

// userEmailContextKey carries the authenticated exe.dev account (from the
// X-ExeDev-Email header the HTTPS proxy stamps) from an HTTP handler down to
// the message recorder, so a user turn's row can be attributed to its author.
// Only the immediate-send path uses this; queued messages persist the email in
// their QueuedMessage entry instead (drain runs on a background context).
type (
	userEmailContextKey         struct{}
	externalMessageIDContextKey struct{}
	replyIDContextKey           struct{}
	turnUserDataContextKey      struct{}
	localCLIRequestContextKey   struct{}
	sentDraftContextKey         struct{}
)

// contextWithUserEmail returns a child context carrying userEmail. An empty
// string is threaded unchanged so a missing header stores NULL.
func contextWithUserEmail(ctx context.Context, userEmail string) context.Context {
	return context.WithValue(ctx, userEmailContextKey{}, userEmail)
}

// userEmailFromContext returns the exe.dev email stamped by contextWithUserEmail,
// or "" if none was set.
func userEmailFromContext(ctx context.Context) string {
	email, _ := ctx.Value(userEmailContextKey{}).(string)
	return email
}

// contextWithExternalMessageID carries a channel message's id, like
// contextWithUserEmail, to the row that records the user turn.
func contextWithExternalMessageID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, externalMessageIDContextKey{}, id)
}

func externalMessageIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(externalMessageIDContextKey{}).(string)
	return id
}

// contextWithReplyID carries a chat message's reply address, like
// contextWithUserEmail, to the write that records or queues the message.
func contextWithReplyID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, replyIDContextKey{}, id)
}

func replyIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(replyIDContextKey{}).(string)
	return id
}

// contextWithSentDraft carries the composer text a chat send to
// conversationID was composed from, like contextWithUserEmail, so the write
// that records or queues the message clears that text in the same Tx. The
// first such write takes it (takeSentDraft): later writes with a context
// derived from this one, to any conversation, clear nothing.
func contextWithSentDraft(ctx context.Context, conversationID string, sent db.SentDraft) (context.Context, *sentDraftClaim) {
	claim := &sentDraftClaim{conversationID: conversationID, sent: sent}
	return context.WithValue(ctx, sentDraftContextKey{}, claim), claim
}

type sentDraftClaim struct {
	conversationID string
	sent           db.SentDraft
	mu             sync.Mutex
	taken          bool
}

// promoted names the version a draft's promoting send consumed, for a send
// that didn't say: the text the draft had as this send promoted it.
func (c *sentDraftClaim) promoted(conv *generated.Conversation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = db.SentDraft{At: conv.DraftUpdatedAt}
}

// take returns the sent text's version once, and only for its conversation.
func (c *sentDraftClaim) take(conversationID string) db.SentDraft {
	if c == nil || c.conversationID != conversationID {
		return db.SentDraft{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.taken {
		return db.SentDraft{}
	}
	c.taken = true
	return c.sent
}

func takeSentDraft(ctx context.Context, conversationID string) db.SentDraft {
	claim, _ := ctx.Value(sentDraftContextKey{}).(*sentDraftClaim)
	return claim.take(conversationID)
}

func contextWithTurnUserData(ctx context.Context, userData any) context.Context {
	return context.WithValue(ctx, turnUserDataContextKey{}, userData)
}

func turnUserDataFromContext(ctx context.Context) any {
	return ctx.Value(turnUserDataContextKey{})
}

func liveDeliveryIDFromContext(ctx context.Context) string {
	data, _ := turnUserDataFromContext(ctx).(liveDeliveryUserData)
	return data.DeliveryID
}

func marshalTurnUserData(ctx context.Context) (json.RawMessage, error) {
	turnData := turnUserDataFromContext(ctx)
	if turnData == nil {
		return nil, nil
	}
	return json.Marshal(turnData)
}

func contextWithLocalCLIRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, localCLIRequestContextKey{}, true)
}

func isLocalCLIRequest(ctx context.Context) bool {
	trusted, _ := ctx.Value(localCLIRequestContextKey{}).(bool)
	return trusted
}

func localCLIHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(contextWithLocalCLIRequest(r.Context())))
	})
}

// recordTurnStartMessage records the user message that starts an agent turn,
// folding the agent_working=true flip and the updated_at bump into the same Tx
// as the message INSERT. This replaces a separate SetAgentWorking(true) commit
// fired right before the insert: a single commit now carries the new message
// AND working=true, so the conversation-list patch can't briefly snapshot a
// stale working=false row (the flicker the old ordering guarded against), and
// we drop two commits (the working flip and the timestamp bump) per turn.
func (s *Server) recordTurnStartMessage(ctx context.Context, conversationID string, message llm.Message, usage llm.Usage, otherUsage []llm.PurposedUsage) (*generated.Message, error) {
	var userData []interface{}
	if turn := turnUserDataFromContext(ctx); turn != nil {
		userData = append(userData, turn)
	}
	params, err := s.buildCreateMessageParams(conversationID, message, usage, otherUsage, userData...)
	if err != nil {
		return nil, err
	}
	params.MarkAgentStart = true
	// Attribute the turn-start user row to its author. recordTurnStartMessage
	// is only ever called with a genuine user message (AcceptUserMessage's
	// turn-start recorder), so unlike buildCreateMessageParams — which also
	// serves tool_result rows that carry MessageRoleUser — it's safe to stamp
	// the email here unconditionally.
	params.UserEmail = userEmailFromContext(ctx)
	params.ExternalMessageID = externalMessageIDFromContext(ctx)
	params.ReplyID = replyIDFromContext(ctx)
	params.SentDraft = takeSentDraft(ctx, conversationID)
	created, err := s.insertMessages(ctx, conversationID, []db.CreateMessageParams{params})
	if err != nil {
		return nil, err
	}
	s.resumeParentCompletions(conversationID)
	return &created[0], nil
}

// resumeParentCompletions reopens report delivery after the user starts new
// work. A send racing with Stop cannot reopen the fence during its teardown.
func (s *Server) resumeParentCompletions(conversationID string) {
	s.mu.Lock()
	if !s.stoppingParents[conversationID] {
		delete(s.stoppedParents, conversationID)
	}
	s.mu.Unlock()
}

// getMessageType determines the message type from an LLM message
func (s *Server) getMessageType(message llm.Message) (db.MessageType, error) {
	// System-generated errors are stored as error type
	if message.ErrorType != llm.ErrorTypeNone {
		return db.MessageTypeError, nil
	}

	switch message.Role {
	case llm.MessageRoleUser:
		return db.MessageTypeUser, nil
	case llm.MessageRoleAssistant:
		return db.MessageTypeAgent, nil
	default:
		// For tool messages, check if it's a tool call or tool result
		for _, content := range message.Content {
			if content.Type == llm.ContentTypeToolUse {
				return db.MessageTypeTool, nil
			}
			if content.Type == llm.ContentTypeToolResult {
				return db.MessageTypeTool, nil
			}
		}
		return db.MessageTypeAgent, nil
	}
}

// convertToLLMMessage converts a database message to an LLM message
func convertToLLMMessage(msg generated.Message) (llm.Message, error) {
	var llmMsg llm.Message
	if msg.LlmData == nil {
		return llm.Message{}, fmt.Errorf("message has no LLM data")
	}
	if err := json.Unmarshal([]byte(*msg.LlmData), &llmMsg); err != nil {
		return llm.Message{}, fmt.Errorf("failed to unmarshal LLM data: %w", err)
	}
	return llmMsg, nil
}

// notifySubscribers publishes newMsgs, or with none just the conversation's
// metadata (e.g. a slug change), to the conversation's subscribers and the
// conversation list.
func (s *Server) notifySubscribers(ctx context.Context, conversationID string, newMsgs ...generated.Message) {
	if len(newMsgs) == 0 {
		// The update may have emptied the queue a turn end waits on.
		defer s.settleTurnEnds(conversationID)
	}
	s.mu.Lock()
	manager, exists := s.activeConversations[conversationID]
	s.mu.Unlock()
	if !exists {
		return
	}

	var conversation generated.Conversation
	err := s.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		conversation, err = q.GetConversation(ctx, conversationID)
		return err
	})
	if err != nil {
		s.logger.Error("Failed to get conversation data for notification", "conversationID", conversationID, "error", err)
		return
	}

	if s.chatSpecificGraphsEnabled.Load() && slices.ContainsFunc(newMsgs, func(m generated.Message) bool {
		return m.Type == string(db.MessageTypeGitInfo) || m.Type == string(db.MessageTypeTool) ||
			m.Type == string(db.MessageTypeUser) || isAgentEndOfTurn(&m)
	}) {
		s.invalidateChatGraph(ctx, conversation, newMsgs)
	}
	if len(newMsgs) == 0 {
		// Broadcast, not Publish: a metadata-only update has no sequence id and
		// must not race the sequenced message publications.
		manager.broadcastStream(StreamResponse{Conversation: &conversation})
	} else {
		// The end-of-turn agent_working flip already happened in the INSERT
		// Tx. Drain any queued messages now that we're idle.
		if slices.ContainsFunc(newMsgs, func(m generated.Message) bool { return isAgentEndOfTurn(&m) }) {
			go manager.drainPendingMessages()
		}
		s.liveCalls.workerActivity(conversation, newMsgs)
		// Context window from the last message that carries usage. Zero is
		// omitted from JSON, so the client keeps its cached value.
		var ctxSize uint64
		for i := len(newMsgs) - 1; i >= 0 && ctxSize == 0; i-- {
			ctxSize = calculateContextWindowSizeFromMsg(&newMsgs[i])
		}
		// Publish at the highest sequence id so resuming subscribers advance
		// past all of them.
		manager.publishStream(newMsgs[len(newMsgs)-1].SequenceID, StreamResponse{
			Messages:          toAPIMessages(newMsgs),
			Conversation:      &conversation,
			ContextWindowSize: ctxSize,
		})
	}
}

// notifyConversationListChanged schedules a coalesced conversation list
// refresh after a successful database commit.
func (s *Server) notifyConversationListChanged() {
	// Deliberately do NOT clear conversationListGitCache here. The cache
	// exists precisely so that the patch recompute (which runs on every DB
	// commit) doesn't shell out to git for every conversation in the list.
	// Git state only changes through user/agent git operations, not through
	// Shelley's own DB writes; the cache's per-read HEAD fingerprint catches
	// real changes (commits, checkouts, resets) on the next list refresh.
	s.conversationListStream.notify()
}

// publicHostname returns the hostname this box has on exe.dev. Everything
// that names the box to its owner asks here: the system prompt, the page,
// links to a conversation and notifications.
//
// On exe.dev it asks the metadata service for the box's name each time, so
// it follows a rename, and so a registered machine, whose own hostname is
// whatever its owner called it, gets the name exe.dev knows it by.
func publicHostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "localhost"
	}
	var env exeenv.Environment
	var name string
	if exeenv.OnExeDev() {
		if e, err := exeenv.Current(); err == nil {
			env = e
			name, _ = exeenv.Name()
		}
	}
	return env.PublicHostname(name, h)
}

// conversationURL returns the full URL for a conversation, using slug if available.
func (s *Server) conversationURL(slug string) string {
	if slug == "" {
		return s.publicURL("/")
	}
	return s.publicURL("/c/" + slug)
}

// publicURL returns the absolute URL of path on the server's public address.
func (s *Server) publicURL(path string) string {
	hostname := publicHostname()
	if s.listenPort == 443 || s.listenPort == 0 {
		return fmt.Sprintf("https://%s%s", hostname, path)
	}
	return fmt.Sprintf("https://%s:%d%s", hostname, s.listenPort, path)
}

// hasActiveDelegatedWork reports whether conversationID has delegated work
// that will wake it: a background job whose exit notice is not queued yet
// (one that has exited counts until then), or a subagent that is working, or
// that owes it a report and will work again.
func (s *Server) hasActiveDelegatedWork(ctx context.Context, conversationID string) (bool, error) {
	var jobs int64
	err := s.db.Queries(ctx, func(q *generated.Queries) (err error) {
		jobs, err = q.CountUnfinishedBackgroundJobs(ctx, conversationID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("count background jobs: %w", err)
	}
	if jobs > 0 {
		return true, nil
	}
	children, err := s.db.GetSubagents(ctx, conversationID)
	if err != nil {
		return false, fmt.Errorf("load subagents: %w", err)
	}
	children = slices.DeleteFunc(children, func(c generated.Conversation) bool {
		return !isManagedChild(c) || isBtwReader(c)
	})
	if slices.ContainsFunc(children, func(c generated.Conversation) bool { return c.AgentWorking }) {
		return true, nil
	}
	// An idle subagent waiting on work of its own reports when that is done.
	// One that has reported need not wake its parent again, though it may
	// keep a job running for good, such as a dev server.
	for _, c := range children {
		if !isDelegatedSubagent(c) {
			continue
		}
		busy, err := s.willWorkAgain(ctx, c.ConversationID)
		if err != nil {
			return false, err
		}
		if !busy {
			continue
		}
		msgs, err := s.db.ListMessages(ctx, c.ConversationID)
		if err != nil {
			return false, fmt.Errorf("list subagent messages: %w", err)
		}
		if owesReport(msgs) {
			return true, nil
		}
	}
	return false, nil
}

// willWorkAgain reports whether conversationID, whose turn ended, is not idle
// after all: delegated work will queue a message when it finishes, or a queued
// message will start a turn, or already has. Delegated work is checked first
// because it queues its message before it stops counting, and draining a
// message marks the conversation working in the transaction that dequeues
// it, so the conversation read after sees the message either way.
func (s *Server) willWorkAgain(ctx context.Context, conversationID string) (bool, error) {
	delegated, err := s.hasActiveDelegatedWork(ctx, conversationID)
	if err != nil || delegated {
		return delegated, err
	}
	return s.turnStarting(ctx, conversationID)
}

// turnStarting reports whether a queued message will start a turn of
// conversationID, or already has. The loop is checked after the conversation
// because it marks the conversation working before it stops reporting the
// turn it took.
func (s *Server) turnStarting(ctx context.Context, conversationID string) (bool, error) {
	conv, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		return false, fmt.Errorf("load conversation: %w", err)
	}
	if conv.AgentWorking {
		return true, nil
	}
	s.mu.Lock()
	cm := s.activeConversations[conversationID]
	s.mu.Unlock()
	if cm != nil && cm.loopWillRunTurn() {
		return true, nil
	}
	queued := db.ParseQueuedMessages(conv.QueuedMessages)
	if len(queued) == 0 {
		return false, nil
	}
	head := queued[0]
	if head.Kind == db.QueuedMessageKindTranscription {
		switch head.State {
		case db.QueuedMessageStateWorking:
			return true, nil // it drains once transcribed
		case db.QueuedMessageStateFailed:
			return false, nil // until the user retries or cancels it
		}
	}
	// Nothing drains the queue of a conversation that is not loaded, nor
	// retries a message that failed to start a turn, before another turn
	// ends or the user acts.
	return cm != nil && cm.undrainableID() != head.ID, nil
}

// turnEndVerdictGrace is how long a turn end's notifications wait for the
// model's verdict on what the conversation awaits.
const turnEndVerdictGrace = 10 * time.Second

// owedTurnEnd is an ended turn whose notifications wait: for the model's
// verdict on whether its conversation awaits the user, or for the work the
// conversation waits on. Its fields are guarded by Server.mu.
type owedTurnEnd struct {
	model string
	// endSeq is the sequence id of the message that ended the turn, if the
	// model is asked about it.
	endSeq int64
	// judging is set while the verdict is awaited.
	judging bool
	// awaiting is the verdict, db.AwaitingUser or db.AwaitingWork, if there
	// is one.
	awaiting string
	// recording is set once the work the conversation was judged to wait on
	// ended without another turn: that it awaits its user after all is
	// being recorded, by the one who will announce the turn end.
	recording bool
	// heldForWork is set once the turn end waited on delegated work.
	heldForWork bool
	// waited is set once the turn end, its verdict in, waited on delegated
	// work or on a queued message.
	waited bool
	// seen is the highest sequence id a client reported seeing meanwhile:
	// see holdTurnEnd.
	seen int64
}

// publishConversationState broadcasts a conversation state update to ALL active
// conversation streams. This allows clients to see the working state of other conversations.
func (s *Server) publishConversationState(state ConversationState) {
	// The conversation list patch stream picks up the working-state change
	// from the SetConversationAgentWorking Tx commit hook — no explicit
	// notify needed here. This function is now responsible only for the
	// per-conversation SSE broadcast and end-of-turn notifications.
	var notifEvent *notifications.Event
	if state.Working {
		// This turn's end is announced instead.
		s.mu.Lock()
		delete(s.owedTurnEnds, state.ConversationID)
		delete(s.judgingTurnEnds, state.ConversationID)
		delete(s.delegatedWaits, state.ConversationID)
		s.mu.Unlock()
	} else {
		notifEvent = s.announceTurnEnd(state.ConversationID, state.Model)
	}
	s.broadcast(StreamResponse{
		ConversationID:    state.ConversationID,
		ConversationState: &state,
		NotificationEvent: notifEvent,
	})
}

// announceTurnEnd sends the notifications for the turn of conversationID that
// just ended, and returns the event the UI raises a browser notification from,
// or nil if nothing was sent. A turn end is announced once the conversation
// awaits its user. The model is asked (see requestAfterTurn), and the
// announcement is owed until it answers. If it says yes, the turn end is
// announced, whatever else is running. If it says no, the conversation
// expects to carry on by itself: its turn end is announced only if delegated
// work it waited on ends without starting another turn (see settleTurnEnds),
// and then that it awaits its user after all is recorded too.
// With no verdict, an idle conversation is announced: one that delegated work
// will wake owes the announcement until it goes idle, since a later turn may
// be the one worth announcing. What is owed is forgotten if the server
// restarts. A conversation whose turn ends nobody is told of (see
// announcesTurnEnds) is followed all the same, for that record.
func (s *Server) announceTurnEnd(conversationID, model string) *notifications.Event {
	ctx := context.Background()
	conv, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		s.logger.Error("Failed to load conversation for end-of-turn notification", "conversationID", conversationID, "error", err)
		return nil
	}
	// Its ancestors may have been waiting on this subagent.
	if isManagedChild(*conv) {
		if conv.ParentConversationID != nil {
			go s.settleTurnEnds(*conv.ParentConversationID)
		}
		return nil
	}
	// An idle compaction is the server's turn, not the user's.
	s.mu.Lock()
	cm := s.activeConversations[conversationID]
	s.mu.Unlock()
	if cm != nil && cm.isIdleCompacting() {
		return nil
	}
	// Owe the announcement before checking for pending work, so whatever
	// ends that work and settles finds it.
	owed := &owedTurnEnd{model: model}
	s.mu.Lock()
	owed.endSeq = s.judgingTurnEnds[conversationID]
	judging := owed.endSeq != 0
	owed.judging = judging
	s.owedTurnEnds[conversationID] = owed
	s.mu.Unlock()
	if judging {
		time.AfterFunc(turnEndVerdictGrace, func() {
			s.mu.Lock()
			waiting := s.owedTurnEnds[conversationID] == owed && owed.judging
			owed.judging = false
			s.mu.Unlock()
			if waiting {
				s.settleTurnEnds(conversationID)
			}
		})
	}
	return s.takeOwedTurnEnd(ctx, conversationID)
}

// turnEndJudged takes the model's verdict on the turn of conversationID that
// ended at endSeq: db.AwaitingUser or db.AwaitingWork, or "" if the model
// was not asked or gave no usable answer. A verdict later than
// turnEndVerdictGrace still counts if the turn end is owed or has a
// delegated wait to settle.
func (s *Server) turnEndJudged(conversationID string, endSeq int64, awaiting string) {
	s.mu.Lock()
	wait := s.delegatedWaits[conversationID] == endSeq
	if s.judgingTurnEnds[conversationID] == endSeq {
		delete(s.judgingTurnEnds, conversationID)
		if wait && awaiting != db.AwaitingUser {
			delete(s.delegatedWaits, conversationID)
		}
	}
	owed := s.owedTurnEnds[conversationID]
	if owed == nil || owed.endSeq != endSeq {
		s.mu.Unlock()
		if wait && awaiting == db.AwaitingUser {
			s.settleDelegatedWait(context.Background(), conversationID)
		}
		return
	}
	owed.judging = false
	if awaiting != "" {
		owed.awaiting = awaiting
	}
	s.mu.Unlock()
	s.settleTurnEnds(conversationID)
}

// announcesTurnEnds reports whether conv's turn ends are announced at all.
// Subagent turns are internal and would just be noise for the user.
// Conversations created with disable_notifications opt out of all end-of-turn
// notifications (push, email, discord, ntfy) and hooks; it is a setting, on
// in the Assistant profile, whose conversations talk to the user directly
// (message_user). So do channel conversations, which the user follows in
// the chat, and archived ones.
func (s *Server) announcesTurnEnds(conv *generated.Conversation) bool {
	return !isManagedChild(*conv) && !db.ParseConversationOptions(conv.ConversationOptions).DisableNotifications &&
		conv.ExternalConversationID == nil && !conv.Archived
}

// settleTurnEnds announces the turn end that conversationID or any of its
// ancestors owes, if it is due now: its verdict came, or the work it waited
// on ended without starting another turn (a subagent that did not report
// back, a queue the user cleared or that cannot drain, a job notice answered
// before it was marked delivered).
func (s *Server) settleTurnEnds(conversationID string) {
	s.mu.Lock()
	none := len(s.owedTurnEnds) == 0 && len(s.delegatedWaits) == 0
	s.mu.Unlock()
	ctx := context.Background()
	for seen := map[string]bool{}; !none && !seen[conversationID]; {
		seen[conversationID] = true
		if event := s.takeOwedTurnEnd(ctx, conversationID); event != nil {
			s.broadcast(StreamResponse{ConversationID: conversationID, NotificationEvent: event})
		}
		conv, err := s.db.GetConversationByID(ctx, conversationID)
		if err != nil || conv.ParentConversationID == nil {
			return
		}
		conversationID = *conv.ParentConversationID
	}
}

// takeOwedTurnEnd sends conversationID's owed turn end if it is due now (see
// announceTurnEnd), and returns the event; nil if nothing was sent.
func (s *Server) takeOwedTurnEnd(ctx context.Context, conversationID string) *notifications.Event {
	defer s.settleDelegatedWait(ctx, conversationID)
	s.mu.Lock()
	owed := s.owedTurnEnds[conversationID]
	s.mu.Unlock()
	if owed == nil {
		return nil
	}
	conv, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.logger.Error("Failed to load conversation for end-of-turn notification", "conversationID", conversationID, "error", err)
		return nil
	}
	if err != nil {
		s.dropOwedTurnEnd(conversationID, owed) // deleted since
		return nil
	}
	// In willWorkAgain's order.
	delegated, err := s.hasActiveDelegatedWork(ctx, conversationID)
	starting := false
	if err == nil {
		starting, err = s.turnStarting(ctx, conversationID)
	}
	if err != nil {
		// Don't announce a finish that may not be one.
		s.logger.Error("Failed to check for pending work", "conversationID", conversationID, "error", err)
		return nil
	}
	s.mu.Lock()
	if s.owedTurnEnds[conversationID] != owed {
		s.mu.Unlock()
		return nil
	}
	awaiting := owed.awaiting
	var send, drop, superseded bool
	switch {
	case owed.recording:
		// Whoever records it announces it, once the record is in.
	case owed.judging:
		// Work that ends before the verdict comes was still waited on.
		owed.heldForWork = owed.heldForWork || delegated
	case starting:
		// That turn's end is announced instead.
		owed.waited = true
	case awaiting == db.AwaitingUser:
		send = true
	case delegated:
		owed.heldForWork, owed.waited = true, true
	case awaiting != "" && !owed.heldForWork:
		// It expects to carry on, on work Shelley can't see: a wakeup it
		// scheduled, say.
		drop = true
	default:
		send = true
		// Work that ended before the verdict came counts as waited on.
		owed.waited = owed.waited || owed.heldForWork
		if awaiting == db.AwaitingWork {
			// The work is over and nothing came of it: the conversation
			// awaits its user after all.
			owed.recording, superseded = true, true
			awaiting = db.AwaitingUser
		}
	}
	// Remember delegated work even when grace expires before the verdict.
	if send && owed.endSeq != 0 && (delegated || owed.heldForWork) &&
		(owed.awaiting == db.AwaitingUser || s.judgingTurnEnds[conversationID] == owed.endSeq) {
		s.delegatedWaits[conversationID] = owed.endSeq
	}
	if drop {
		delete(s.owedTurnEnds, conversationID)
	}
	s.mu.Unlock()
	if drop {
		s.logger.Info("Turn end not announced: the conversation does not await its user", "conversationID", conversationID)
	}
	if !send {
		return nil
	}
	if superseded {
		// Before the announcement, so those it brings find the conversation
		// awaiting them. If the record fails, they are brought all the same:
		// better a list that lags than a user not told.
		s.logger.Info("The work the conversation waited on ended without another turn: it awaits its user", "conversationID", conversationID)
		s.recordTurnEnd(ctx, conversationID, db.TurnEnd{SequenceID: owed.endSeq, Awaiting: awaiting})
		// The write took a while: the conversation may have been archived.
		if conv, err = s.db.GetConversationByID(ctx, conversationID); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				s.logger.Error("Failed to load conversation for end-of-turn notification", "conversationID", conversationID, "error", err)
			}
			s.dropOwedTurnEnd(conversationID, owed)
			return nil
		}
	}
	if !s.announcesTurnEnds(conv) {
		// What the conversation awaits is on record; nobody is told.
		s.dropOwedTurnEnd(conversationID, owed)
		return nil
	}
	return s.sendTurnEnd(ctx, conv, owed, awaiting)
}

// A turn may have announced while still waiting on work or on its verdict.
func (s *Server) settleDelegatedWait(ctx context.Context, conversationID string) {
	s.mu.Lock()
	seq := s.delegatedWaits[conversationID]
	judging := s.judgingTurnEnds[conversationID] == seq
	s.mu.Unlock()
	if seq == 0 || judging {
		return
	}
	busy, err := s.willWorkAgain(ctx, conversationID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.logger.Error("Failed to check for pending work", "conversationID", conversationID, "error", err)
		return
	}
	if busy {
		return
	}
	marker, err := s.db.ClearTurnEndWait(ctx, conversationID, seq)
	if err != nil {
		s.logger.Error("Failed to clear turn end wait", "conversationID", conversationID, "error", err)
		return
	}
	s.mu.Lock()
	if s.delegatedWaits[conversationID] == seq {
		delete(s.delegatedWaits, conversationID)
	}
	s.mu.Unlock()
	if marker != nil {
		s.publishTurnEnd(ctx, conversationID, marker)
	}
}

// recordTurnEnd records and publishes turnEnd.
func (s *Server) recordTurnEnd(ctx context.Context, conversationID string, turnEnd db.TurnEnd) {
	marker, err := s.db.RecordTurnEnd(ctx, conversationID, turnEnd)
	if err != nil {
		s.logger.Error("Failed to record turn end", "conversationID", conversationID, "error", err)
		return
	}
	s.publishTurnEnd(ctx, conversationID, marker)
}

func (s *Server) publishTurnEnd(ctx context.Context, conversationID string, marker *generated.Message) {
	data := StreamResponse{ConversationID: conversationID, Messages: toAPIMessages([]generated.Message{*marker})}
	if conv, err := s.db.GetConversationByID(ctx, conversationID); err == nil {
		data.Conversation = conv
	}
	// Not notifySubscribers, which publishes nothing for a conversation
	// whose manager went idle, as it may have while the work ran. Whoever
	// has the conversation open needs the row all the same, to have seen
	// the conversation through the sequence id its announcement names.
	s.mu.Lock()
	manager, pub := s.activeConversations[conversationID], s.streamPub
	s.mu.Unlock()
	switch {
	case manager != nil:
		manager.publishStream(marker.SequenceID, data)
	case pub != nil:
		pub.Broadcast(data)
	}
}

// dropOwedTurnEnd forgets owed, if it is still owed.
func (s *Server) dropOwedTurnEnd(conversationID string, owed *owedTurnEnd) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owedTurnEnds[conversationID] == owed {
		delete(s.owedTurnEnds, conversationID)
	}
}

// sendTurnEnd sends conv's end-of-turn notifications, if owed is still owed:
// to the hooks directory now, and to notification channels and end-of-turn
// hooks unless a client sees the turn end first (see holdTurnEnd). A
// conversation with a reply address posts there instead of those pushes.
// awaiting is the model's verdict on the turn, if any. It returns the
// event; nil if nothing was sent.
func (s *Server) sendTurnEnd(ctx context.Context, conv *generated.Conversation, owed *owedTurnEnd, awaiting string) *notifications.Event {
	model := owed.model
	// From conv, not the manager: an owed turn end may settle after the
	// manager was cleaned up.
	hooks := db.ParseConversationOptions(conv.ConversationOptions).EndOfTurnHooks
	// Auto-configure exe.dev push: deliver end-of-turn notifications
	// to the notify gateway when the VM has the integration and the
	// user hasn't disabled it. This reuses the existing end-of-turn
	// hook path, deduped by URL so it collapses with the hook the iOS
	// app registers (one push, not two); when disabled it strips any
	// gateway hook so the toggle reliably silences pushes.
	hooks = withExeNotifyHook(hooks, s.exeNotifyEnabled(ctx))

	slug := derefString(conv.Slug)
	hostname := publicHostname()
	payload := notifications.AgentDonePayload{
		Hostname:          hostname,
		Model:             model,
		ConversationTitle: slug,
		ConversationURL:   s.conversationURL(slug),
		VMName:            strings.TrimSuffix(hostname, ".exe.xyz"),
	}
	// The literal latest agent message is often a tool-only turn (e.g.
	// agent ended on `git status`), which produces a useless "Agent
	// finished" notification. Walk back through every agent message
	// since the most recent user message and pick the newest one with
	// real text content; if none, summarize the last tool call.
	if msgs, err := s.db.ListAgentMessagesSinceLastUser(ctx, conv.ConversationID); err == nil {
		payload.FinalResponse = finalResponseBody(msgs)
	}
	seq, err := s.db.GetMaxSequenceID(ctx, conv.ConversationID)
	if err != nil {
		s.logger.Error("Failed to load sequence for end-of-turn notification", "conversationID", conv.ConversationID, "error", err)
		seq = math.MaxInt64 // no client saw it
	}
	event := notifications.Event{
		Type:           notifications.EventAgentDone,
		ConversationID: conv.ConversationID,
		Timestamp:      time.Now(),
		Payload:        payload,
		SequenceID:     seq,
	}
	// The pushes speak of the turn's end, not of what was recorded about
	// it since.
	seenSeq := seq
	if owed.endSeq != 0 && owed.endSeq < seq {
		seenSeq = owed.endSeq
	}
	pushCtx := context.WithoutCancel(ctx)
	// With a reply address, whoever prompted the conversation is told in
	// the user's place, seen or not: see sendReply.
	replyID, err := s.db.ConversationReply(ctx, conv.ConversationID)
	if err != nil {
		s.logger.Error("Failed to look for a reply address", "conversationID", conv.ConversationID, "error", err)
	}
	viaGateway := replyID == "" && slices.ContainsFunc(hooks, func(h db.ConversationHook) bool { return h.URL == exeNotifyGatewayURL })
	held := s.holdTurnEnd(conv.ConversationID, seenSeq, owed, viaGateway, func() func() {
		if replyID != "" {
			return nil
		}
		// The conversation may have been renamed while the pushes were held.
		current, err := s.db.GetConversationByID(pushCtx, conv.ConversationID)
		if err != nil {
			s.logger.Error("Failed to load conversation for end-of-turn pushes", "conversationID", conv.ConversationID, "error", err)
			return nil
		}
		pushPayload := payload
		pushPayload.ConversationTitle = derefString(current.Slug)
		pushPayload.ConversationURL = s.conversationURL(pushPayload.ConversationTitle)
		pushEvent := event
		pushEvent.Payload = pushPayload
		return func() {
			for _, hook := range hooks {
				go s.sendEndOfTurnHook(pushCtx, hook, pushEvent)
			}
			s.notifDispatcher.Dispatch(pushCtx, pushEvent)
		}
	})
	if !held {
		return nil // another turn started meanwhile
	}
	if replyID != "" {
		// Spent before it is sent, and only this one: a prompt arriving
		// meanwhile keeps its own.
		if err := s.db.SpendConversationReply(ctx, conv.ConversationID, replyID); err != nil {
			s.logger.Error("Failed to spend reply address", "conversationID", conv.ConversationID, "error", err)
		}
		go s.sendReply(pushCtx, conv.ConversationID, replyID)
	}
	// The end-of-turn hook is a side-channel for local automation
	// (sounds, desktop notifications, etc). Fire-and-forget on a
	// background goroutine so a slow hook doesn't delay the SSE
	// "agent done" broadcast — but still log non-nil errors so a
	// broken hook is visible.
	input := EndOfTurnHookInput{
		Type:            "end_of_turn",
		ConversationID:  event.ConversationID,
		Timestamp:       event.Timestamp,
		Hostname:        payload.Hostname,
		Model:           payload.Model,
		Slug:            payload.ConversationTitle,
		ConversationURL: payload.ConversationURL,
		VMName:          payload.VMName,
		FinalResponse:   payload.FinalResponse,
		Awaiting:        awaiting,
	}
	go func() {
		err := RunEndOfTurnHookIn(s.hooksDir, input)
		if err != nil {
			s.logger.Error("end-of-turn hook failed", "conversationID", input.ConversationID, "error", err)
		}
		s.hookHealth.complete(context.WithoutCancel(ctx), input.ConversationID, err)
	}()
	return &event
}

// broadcast sends a per-conversation event to every stream.
func (s *Server) broadcast(data StreamResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streamPub != nil {
		s.streamPub.Broadcast(data)
	}
	// Legacy /api/conversation/<id>/stream subscribers (iOS, CLI) still
	// receive state updates via the per-conversation subpub.
	for _, manager := range s.activeConversations {
		manager.subpub.Broadcast(data)
	}
}

// IsAgentWorking returns whether the agent is currently working on the given conversation.
// Returns false if the conversation doesn't have an active manager.
func (s *Server) IsAgentWorking(conversationID string) bool {
	s.mu.Lock()
	manager, exists := s.activeConversations[conversationID]
	s.mu.Unlock()
	if !exists {
		return false
	}
	return manager.IsAgentWorking()
}

// stopAllConversations stops every active conversation loop and cleans up
// their tool sets. Used on graceful shutdown to ensure browser subprocesses
// (headless-shell and its descendants) are killed. Returns when every loop
// has stopped or ctx is done. On timeout, lingering stopLoop goroutines keep
// running in the background; if the process exits before they finish their
// browser groups will be orphaned, but that's a strict improvement over the
// previous unbounded behavior.
func (s *Server) stopAllConversations(ctx context.Context) {
	s.mu.Lock()
	managers := make([]*ConversationManager, 0, len(s.activeConversations))
	for id, manager := range s.activeConversations {
		managers = append(managers, manager)
		delete(s.activeConversations, id)
	}
	s.mu.Unlock()

	// stopLoop can block briefly waiting for browser process exit. Run them
	// in parallel so a slow browser doesn't serialize shutdown across many
	// conversations.
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for _, manager := range managers {
			wg.Add(1)
			go func(m *ConversationManager) {
				defer wg.Done()
				m.stopLoop()
			}(manager)
		}
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
		s.logger.Warn("Conversation cleanup timed out, leaving stopLoop in background", "count", len(managers))
	}
}

// Cleanup removes inactive conversation managers
func (s *Server) Cleanup() {
	// Collect managers to clean up under the lock, but don't call stopLoop
	// while holding s.mu. stopLoop can block on browser shutdown, and holding
	// s.mu would block all /api/conversations requests and getOrCreateConversationManager.
	var toCleanup []*ConversationManager
	var toCleanupIDs []string

	s.mu.Lock()
	now := time.Now()
	for id, manager := range s.activeConversations {
		// Remove managers that have been inactive for more than 30 minutes.
		// A manager whose agent is mid-turn is NEVER inactive, no matter how
		// stale lastActivity looks: long-running tool calls (e.g. a shell
		// command that runs for an hour) don't Touch the manager. Evicting it would tear down the loop context mid-flight,
		// cancelling in-flight tool calls and LLM requests and orphaning the
		// turn. Queued work lives in the DB, so it does not pin a manager.
		manager.mu.Lock()
		lastActivity := manager.lastActivity
		busy := manager.agentWorking || manager.draining
		manager.mu.Unlock()
		if !busy && now.Sub(lastActivity) > 30*time.Minute {
			toCleanup = append(toCleanup, manager)
			toCleanupIDs = append(toCleanupIDs, id)
			delete(s.activeConversations, id)
		}
	}
	s.mu.Unlock()

	// Stop loops outside the lock to avoid blocking other requests.
	for i, manager := range toCleanup {
		manager.stopLoop()
		s.logger.Debug("Cleaned up inactive conversation", "conversationID", toCleanupIDs[i])
		// Nothing drains its queue now.
		s.settleTurnEnds(toCleanupIDs[i])
	}
}

// Start starts the HTTP server and handles the complete lifecycle
func (s *Server) Start(port string) error {
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		s.logger.Error("Failed to create listener", "error", err, "port_info", getPortOwnerInfo(port))
		return err
	}
	return s.StartWithListeners(listener, "")
}

// tcpHandler wraps mux in the TCP listener's full middleware (applied in
// reverse order: last added = first executed).
func (s *Server) tcpHandler(mux http.Handler) http.Handler {
	h := LoggerMiddleware(s.logger)(mux)
	h = http.NewCrossOriginProtection().Handler(h)
	if s.requireHeader != "" {
		h = RequireHeaderMiddleware(s.requireHeader)(h)
	}
	return s.framingPolicy(h)
}

// StartWithListeners starts the HTTP server on the given web listener (TCP, or
// a Unix socket with -listen-unix) and optionally
// also on a Unix socket. The TCP listener gets full middleware (framing, CSRF, requireHeader, logger).
// The Unix socket listener gets only the logger middleware (no CSRF, no requireHeader)
// since it is local and trusted.
func (s *Server) StartWithListeners(tcpListener net.Listener, socketPath string) error {
	if err := s.initResourceMonitors(context.Background()); err != nil {
		return err
	}
	if err := s.initHookHealth(context.Background()); err != nil {
		return err
	}

	// agent_working is runtime-only state. Decide what to do with the values the
	// previous process left behind BEFORE serving: an ordinary restart or crash
	// records durable interruption bits and clears them, while an
	// upgrade-with-restart hands back the conversations that were mid-turn so we
	// can resume them once the server is up.
	resumeTurns, err := s.db.ConsumeResumeAfterUpgrade(context.Background(), s.recoverInterruptedSubagents)
	if db.IsDiskFull(err) {
		// Serve anyway, or the user only sees the proxy's bare 502 instead of
		// the full disk. The next start retries; until then, conversations
		// left mid-turn still look busy.
		s.logger.Error("Failed to recover agent_working state; serving anyway", "error", err)
	} else if err != nil {
		s.logger.Error("Failed to recover agent_working state", "error", err)
		return err
	}
	// Action runs the previous process left running ended with it.
	if err := s.db.InterruptActionRuns(context.Background()); err != nil {
		return fmt.Errorf("interrupt action runs: %w", err)
	}

	// A texted chat's conversation becomes the Assistant before any request
	// needs it.
	if err := s.loadWorkspace(context.Background()); err != nil {
		s.logger.Error("Failed to load the workspace", "error", err)
		return err
	}

	// Set up shared mux with routes
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)

	tcpServer := &http.Server{
		Handler: s.tcpHandler(mux),
	}

	// Listen on the socket before serving: conversations export it as SHELLEY_SOCKET.
	var unixListener net.Listener
	if s.SocketListener != nil {
		unixListener = s.SocketListener
		s.socketPath = unixListener.Addr().String()
	} else if socketPath != "" {
		if unixListener, err = s.listenSocket(socketPath); err != nil {
			s.logger.Error("Failed to create Unix socket listener", "error", err, "path", socketPath)
			tcpListener.Close()
			return err
		}
	}

	// Start cleanup routine
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			s.Cleanup()
		}
	}()

	// Start auto-upgrade routine
	go s.autoUpgradeRoutine()
	go s.idleRestartRoutine()
	go s.modelRefreshRoutine(s.shutdownCh)

	// Get actual port from listener. With -listen-unix the web UI is reachable
	// only through a Unix socket; there is no port then, and
	// SHELLEY_PORT/SHELLEY_URL go unset.
	var actualPort int
	listenURL := "unix:" + tcpListener.Addr().String()
	if addr, ok := tcpListener.Addr().(*net.TCPAddr); ok {
		actualPort = addr.Port
		listenURL = fmt.Sprintf("http://localhost:%d", actualPort)
	}
	s.listenPort = actualPort

	// Recover before requests or resumed turns can report the same jobs.
	if err := s.recoverBackgroundJobs(context.Background()); err != nil {
		s.logger.Error("Failed to recover background jobs", "error", err)
	}
	if err := s.partylines.start(); err != nil {
		s.logger.Error("Failed to watch party lines", "error", err)
	}

	// Start TCP server in goroutine
	serverErrCh := make(chan error, 2)
	go func() {
		s.logger.Info("Server starting", "port", actualPort, "url", listenURL)
		if err := tcpServer.Serve(tcpListener); err != nil && err != http.ErrServerClosed {
			serverErrCh <- err
		}
	}()

	// Optionally start Unix socket server
	var socketServer *http.Server
	if unixListener != nil {
		// Unix socket handler: relaxed middleware (only logger, no CSRF or
		// requireHeader). Mark it trusted so the CLI may attach sender
		// provenance that browser/TCP callers cannot forge. Same-UID processes
		// still self-report the sender ID; this is attribution, not proof of
		// which conversation launched the process.
		socketHandler := LoggerMiddleware(s.logger)(localCLIHandler(mux))

		socketServer = &http.Server{
			Handler: socketHandler,
		}

		go func() {
			s.logger.Info("Unix socket server starting", "path", s.socketPath)
			if err := socketServer.Serve(unixListener); err != nil && err != http.ErrServerClosed {
				serverErrCh <- err
			}
		}()
	}

	// Resume conversations interrupted by an upgrade restart now that the
	// listeners (and therefore ports, streams and the subagent runner) are live.
	// Channel queues drain now, and again once the resumes settle: a resumed
	// turn drains its queue when it ends, but one whose resume failed is left
	// idle. Draining twice is harmless; idle drains coalesce.
	go s.recoverChannelQueues(context.Background())
	go func() {
		s.resumeInterruptedConversations(context.Background(), resumeTurns)
		if len(resumeTurns) > 0 {
			s.recoverChannelQueues(context.Background())
		}
	}()

	// Recover durable queued transcription workers independently of browser
	// connections and request lifetimes.
	go s.recoverQueuedTranscriptions(context.Background())
	s.startConversationVMCleanup()
	s.startActionReports()

	// Wait for shutdown signal or server error
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-serverErrCh:
		s.logger.Error("Server failed", "error", err)
		close(s.shutdownCh)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if waitErr := s.waitActions(ctx); waitErr != nil {
			s.logger.Error("Project actions did not stop", "error", waitErr)
		}
		return err
	case <-quit:
		s.logger.Info("Shutting down server")
	}

	// Signal background routines to stop
	close(s.shutdownCh)

	// Graceful shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.waitActions(ctx); err != nil {
		s.logger.Error("Project actions did not stop", "error", err)
	}

	// Stop active conversation loops so their tool sets (notably the browser,
	// which spawns headless-shell + descendants) are cleaned up. Without this
	// we'd rely on process exit + chromedp's Pdeathsig, which only kills the
	// direct child and leaves zygote/renderer/GPU processes orphaned. Bound
	// it by the shutdown context so a hung stopLoop can't starve HTTP
	// shutdown's deadline.
	s.stopAllConversations(ctx)
	// Before HTTP shutdown, which waits for in-flight MCP requests.
	s.mcp.Close()

	if err := tcpServer.Shutdown(ctx); err != nil {
		s.logger.Error("TCP server forced to shutdown", "error", err)
	}

	if socketServer != nil {
		if err := socketServer.Shutdown(ctx); err != nil {
			s.logger.Error("Unix socket server forced to shutdown", "error", err)
		}
		if s.SocketListener == nil {
			os.Remove(s.socketPath)
		}
	}

	s.logger.Info("Server exited")
	return nil
}

// autoUpgradeRoutine checks for upgrades every 24 hours if auto-upgrade is enabled
func (s *Server) autoUpgradeRoutine() {
	// Wait a bit before starting to let the server fully initialize
	timer := time.NewTimer(1 * time.Minute)
	defer timer.Stop()

	select {
	case <-timer.C:
		// Continue to main loop
	case <-s.shutdownCh:
		return
	}

	// Do initial check after startup delay
	s.tryAutoUpgrade()

	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.tryAutoUpgrade()
		case <-s.shutdownCh:
			return
		}
	}
}

// autoUpgradeEnabled reports whether auto-upgrade is on.
// It defaults to enabled; only an explicit "false" disables it.
func (s *Server) autoUpgradeEnabled(ctx context.Context) bool {
	val, err := s.db.GetSetting(ctx, "auto_upgrade")
	return err == nil && val != "false"
}

// tryAutoUpgrade attempts to upgrade if auto-upgrade is enabled and server is idle
func (s *Server) tryAutoUpgrade() {
	ctx := context.Background()

	if !s.autoUpgradeEnabled(ctx) {
		return
	}

	// Check for updates first
	versionInfo, err := s.versionChecker.Check(ctx, true)
	if err != nil {
		s.logger.Error("Auto-upgrade version check failed", "error", err)
		return
	}

	if !versionInfo.HasUpdate {
		s.logger.Debug("Auto-upgrade: no update available")
		return
	}

	if versionInfo.Customized {
		s.logger.Info("Auto-upgrade: skipping customized build (upgrade via rebase; see customizing-shelley skill)")
		return
	}

	// Every release looks newer to a dev build, so auto-upgrading would
	// silently replace the developer's binary with the release.
	if versionInfo.DevBuild {
		s.logger.Info("Auto-upgrade: skipping dev build (no release tag)")
		return
	}

	s.logger.Info("Auto-upgrade: update available", "current", versionInfo.CurrentTag, "latest", versionInfo.LatestTag)

	// Try to find an idle spot for up to 1 hour (check every 10 minutes)
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	timeout := time.After(1 * time.Hour)

	// Check immediately first
	if s.isServerIdle() && s.performUpgradeAndRestart(ctx, versionInfo) {
		return
	}

	s.logger.Info("Auto-upgrade: waiting for idle window (will retry for 1 hour)")

	for {
		select {
		case <-ticker.C:
			if s.isServerIdle() && s.performUpgradeAndRestart(ctx, versionInfo) {
				return
			}
			s.logger.Debug("Auto-upgrade: server still busy, will retry")
		case <-timeout:
			s.logger.Info("Auto-upgrade: timed out waiting for idle window (1 hour)")
			return
		case <-s.shutdownCh:
			return
		}
	}
}

// isServerIdle checks if any conversations are actively running
func (s *Server) isServerIdle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, cm := range s.activeConversations {
		if cm.IsAgentWorking() {
			return false
		}
	}
	return true
}

// performUpgradeAndRestart performs the upgrade and restarts the server. It
// returns false, having done nothing, if the server can't restart yet (a
// project action runs).
func (s *Server) performUpgradeAndRestart(ctx context.Context, versionInfo *VersionInfo) bool {
	if err := s.prepareRestart(ctx); err != nil {
		s.logger.Info("Auto-upgrade: can't restart yet", "error", err)
		return false
	}
	s.logger.Info("Auto-upgrade: starting upgrade", "current", versionInfo.CurrentTag, "latest", versionInfo.LatestTag)

	err := s.versionChecker.DoUpgrade(ctx)
	if err != nil {
		s.releaseRestart()
		s.logger.Error("Auto-upgrade failed", "error", err)
		return true
	}

	s.logger.Info("Auto-upgrade complete, restarting")

	time.Sleep(100 * time.Millisecond)
	s.restartAfterUpgrade()
	return true
}

// listenSocket listens on the Unix socket at socketPath, made absolute, or
// at the next free variant of it (see resolveSocketPath), and records the
// path in s.socketPath.
func (s *Server) listenSocket(socketPath string) (net.Listener, error) {
	abs, err := filepath.Abs(socketPath)
	if err != nil {
		return nil, err
	}
	s.socketPath = resolveSocketPath(abs, s.logger)
	if err := os.MkdirAll(filepath.Dir(s.socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	ln, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return nil, err
	}
	// Make socket accessible to the current user only
	if err := os.Chmod(s.socketPath, 0o600); err != nil {
		s.logger.Warn("Failed to chmod socket", "path", s.socketPath, "error", err)
	}
	return ln, nil
}

// resolveSocketPath finds an available socket path. If the requested path has a
// stale socket file (no one listening), it removes the file and returns the path.
// If the socket is actively in use, it appends -2, -3, etc. to the base name.
func resolveSocketPath(requested string, logger *slog.Logger) string {
	path := requested
	for i := 0; i < 10; i++ {
		if i > 0 {
			// e.g. shelley.sock → shelley-2.sock
			ext := filepath.Ext(requested)
			base := strings.TrimSuffix(requested, ext)
			path = fmt.Sprintf("%s-%d%s", base, i+1, ext)
		}

		_, err := os.Stat(path)
		if os.IsNotExist(err) {
			// Path is free
			return path
		}
		if err != nil {
			// Can't stat — try it anyway
			return path
		}

		// File exists — check if it's a live socket
		conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
		if err != nil {
			// Stale socket — remove and use this path
			os.Remove(path)
			if path != requested {
				logger.Info("Removed stale socket", "path", path)
			}
			return path
		}
		conn.Close()

		// Socket is live — another instance is using it, try next
		logger.Info("Socket in use, trying next", "path", path)
	}

	// All slots taken, return the last one and let Listen fail with a clear error
	return path
}

// getPortOwnerInfo tries to identify what process is using a port.
// Returns a human-readable string with the PID and process name, or an error message.
func getPortOwnerInfo(port string) string {
	// Use lsof to find the process using the port
	cmd := exec.Command("lsof", "-i", ":"+port, "-sTCP:LISTEN", "-n", "-P")
	output, err := cmd.Output()
	if err != nil {
		return fmt.Sprintf("(unable to determine: %v)", err)
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) < 2 {
		return "(no process found)"
	}

	// Parse lsof output: COMMAND PID USER FD TYPE DEVICE SIZE/OFF NODE NAME
	// Skip the header line
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			command := fields[0]
			pid := fields[1]
			return fmt.Sprintf("pid=%s process=%s", pid, command)
		}
	}

	return "(could not parse lsof output)"
}

// withExeNotifyHook reconciles the exe.dev notify-gateway end-of-turn hook with
// the enabled state. When enabled it ensures exactly one gateway hook is
// present (deduping against the iOS app's own registration of the same URL).
// When disabled it removes any gateway hook — including one the iOS app
// registered — so the toggle reliably means "no exe.dev pushes".
func withExeNotifyHook(hooks []db.ConversationHook, enabled bool) []db.ConversationHook {
	out := hooks[:0:0] // never mutate the caller's backing array
	hasGateway := false
	for _, h := range hooks {
		if h.URL == exeNotifyGatewayURL {
			if !enabled || hasGateway {
				continue // drop when disabled, or dedupe duplicates
			}
			hasGateway = true
		}
		out = append(out, h)
	}
	if enabled && !hasGateway {
		out = append(out, db.ConversationHook{URL: exeNotifyGatewayURL})
	}
	return out
}

// endOfTurnPushCategory is the APNs notification category attached to
// end-of-turn pushes. It is a contract with the client: the client
// registers the inline "Reply" action against this exact identifier and
// shows the reply button only for categories it recognizes.
//
// The "_V2" generation gates replies on a server that can actually accept
// them. The original (un-suffixed) category was emitted by server builds
// whose chat handler silently 400'd a reply that omitted the model on any
// conversation running a non-default model — the reply never reached the
// agent. Because the category and that fix both live in the server, a
// build emits the V2 category iff it carries the fix, so a client gated on
// V2 never offers a reply to a server that would drop it. Bump the
// generation again if a future change alters what the client may assume
// about end-of-turn pushes.
const endOfTurnPushCategory = "SHELLEY_END_OF_TURN_MESSAGE_V2"

const shelleyConversationIDHeader = "Shelley-Conversation-Id"

func (s *Server) sendEndOfTurnHook(ctx context.Context, hook db.ConversationHook, event notifications.Event) {
	payload, ok := event.Payload.(notifications.AgentDonePayload)
	if !ok {
		return
	}

	// Push notifications: prefer slug as the title and hostname as the
	// subtitle, so iOS renders the (more useful) slug in the bold first
	// line and the host in a smaller line below. Falls back gracefully
	// when either is missing.
	title, subtitle := pushTitleAndSubtitle(payload.Hostname, payload.ConversationTitle)
	body := payload.FinalResponse
	if body == "" {
		body = "Agent finished"
	}
	if len(body) > 4096 {
		body = body[:4093] + "..."
	}

	data := map[string]string{
		"type":            "shelley_conversation",
		"conversation_id": event.ConversationID,
	}
	if payload.VMName != "" {
		data["vm_name"] = payload.VMName
	}
	if payload.ConversationURL != "" {
		data["conversation_url"] = payload.ConversationURL
	}
	if payload.ConversationTitle != "" {
		data["conversation_title"] = payload.ConversationTitle
	}

	hookPayload := map[string]any{
		"title":     title,
		"body":      body,
		"data":      data,
		"category":  endOfTurnPushCategory,
		"thread_id": exePushThreadID(event.ConversationID),
	}
	if subtitle != "" {
		hookPayload["subtitle"] = subtitle
	}
	bodyBytes, err := json.Marshal(hookPayload)
	if err != nil {
		s.logger.Warn("failed to marshal end-of-turn hook", "conversationID", event.ConversationID, "error", err)
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, hook.URL, bytes.NewReader(bodyBytes))
	if err != nil {
		s.logger.Warn("failed to create end-of-turn hook request", "conversationID", event.ConversationID, "error", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if event.ConversationID != "" {
		req.Header.Set(shelleyConversationIDHeader, event.ConversationID)
	}

	resp, err := s.hookHTTPClient().Do(req)
	if err != nil {
		s.logger.Warn("failed to send end-of-turn hook", "conversationID", event.ConversationID, "error", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		s.logger.Warn("end-of-turn hook failed", "conversationID", event.ConversationID, "status", resp.Status)
	}
}

func (s *Server) hookHTTPClient() *http.Client {
	if s.hookClient != nil {
		return s.hookClient
	}
	return http.DefaultClient
}

// exePushThreadID is the notify gateway thread of a conversation's pushes:
// clearing it removes them from the user's devices.
func exePushThreadID(conversationID string) string {
	return "shelley/" + conversationID
}

func validateConversationHookURL(rawURL string) error {
	if rawURL == "" {
		return fmt.Errorf("url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("url scheme must be http or https")
	}
	if _, err := os.Stat("/exe.dev"); err == nil && !strings.HasSuffix(u.Hostname(), ".int.exe.xyz") {
		return fmt.Errorf("hook url host must end in .int.exe.xyz")
	}
	return nil
}
