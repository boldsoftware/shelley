package models

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/ant"
	"shelley.exe.dev/llm/gem"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/llm/oai"
	"shelley.exe.dev/llm/predictable"
	"shelley.exe.dev/models/modelsdev"
	"shelley.exe.dev/siwc"
)

// Provider identifies an LLM upstream API family.
type Provider string

const (
	ProviderOpenAI    Provider = "openai"
	ProviderAnthropic Provider = "anthropic"
	ProviderFireworks Provider = "fireworks"
	ProviderGemini    Provider = "gemini"
	ProviderXAI       Provider = "xai"
	ProviderBuiltIn   Provider = "builtin"
)

// SourceCustomLabel is the label used for custom (DB-backed) models.
const SourceCustomLabel = "custom"

// Provider-default BARE base URLs (origins). API-protocol path suffixes
// like "/v1" or "/v1/messages" are appended by the per-API-type service
// factory in Model.Build — keeping that knowledge out of the catalog
// and out of any caller that hands a baseURL to Build.
const (
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	DefaultOpenAIBaseURL    = "https://api.openai.com"
	DefaultFireworksBaseURL = "https://api.fireworks.ai/inference"
	DefaultGeminiBaseURL    = "https://generativelanguage.googleapis.com"
	DefaultXAIBaseURL       = "https://api.x.ai"
)

// APIType identifies the wire protocol Shelley uses to talk to a model.
// Multiple APIType values can share a Provider (notably OpenAI: Responses
// API vs. Chat Completions).
type APIType string

const (
	APITypeAnthropicMessages  APIType = "anthropic-messages"
	APITypeOpenAIResponses    APIType = "openai-responses"
	APITypeOpenAIChat         APIType = "openai-chat-completions"
	APITypeGemini             APIType = "gemini"
	APITypeGeminiInteractions APIType = "gemini-interactions"
	APITypeBuiltIn            APIType = "builtin"
)

// Model is one entry in Shelley's catalog of built-in models.
type Model struct {
	// ID is the user-facing identifier.
	ID string

	// Provider is the upstream API family.
	Provider Provider

	// Description is a human-readable description.
	Description string

	// APIModelName is the model name sent on the wire (e.g. "claude-opus-4-7").
	// Also used to match against an LLM integration's /v1/models allow-list.
	APIModelName string

	// APIType identifies the wire protocol used to talk to this model.
	APIType APIType

	// DefaultBaseURL is the base URL the provider package uses when no
	// explicit URL is configured. Shown in `shelley models` so users can
	// see exactly which endpoint each model will be reached at.
	DefaultBaseURL string

	// OpenAI is the client metadata (verbosity, apply_patch, canonical URL,
	// image support) for OpenAI-protocol models; zero for other APIs.
	OpenAI oai.Model
}

// Build constructs an llm.Service for this model given a BARE base URL
// (origin + any non-API prefix, e.g. "https://llm.int.exe.xyz", or "" for
// the provider package default), an API key, and an HTTP client.
// APIEndpoint appends the protocol path; callers never encode it.
func (m Model) Build(baseURL, apiKey string, httpc *http.Client) llm.Service {
	if m.APIType == APITypeBuiltIn {
		return predictable.NewService()
	}
	cfg := ServiceConfig{
		APIType: m.APIType, URL: APIEndpoint(m.APIType, baseURL), APIKey: apiKey, HTTPC: httpc,
		Model: m.APIModelName, SupportsImages: true,
		OpenAIModel: m.OpenAI, ProviderName: string(m.Provider),
		ThinkingBinding: m.Provider == ProviderAnthropic,
	}
	if m.APIType == APITypeOpenAIResponses || m.APIType == APITypeOpenAIChat {
		cfg.SupportsImages = m.OpenAI.SupportsImages
	}
	return NewService(cfg)
}

// Built is a ready-to-use model, shaped to mirror a row in the custom
// models database table. The Manager treats built-in and custom models
// uniformly via this struct.
type Built struct {
	ID string
	// Aliases are IDs this model had before its integration's naming
	// changed; lookups by them find it (see modelsources.integrationModelIDs).
	Aliases     []string
	DisplayName string
	Provider    Provider
	Mode        string
	Source      string // human-readable origin ("exe.dev gateway", "$ANTHROPIC_API_KEY", "custom", ...)
	ReleaseDate string // ISO date from models.dev; empty when unknown
	Service     llm.Service
	// ServiceRevision identifies the connection, not its label or catalog position.
	ServiceRevision uint64

	// APIModelName is the model name sent on the wire, used for models.dev
	// lookups (see Model.APIModelName).
	APIModelName string

	// APIType is the wire protocol used to talk to this model.
	APIType APIType

	// BaseURL is the resolved upstream base URL (after applying any source
	// override on top of the catalog's DefaultBaseURL).
	BaseURL string

	// ContextWindow is the model's context window from its source catalog
	// (e.g. an integration's /models.json limits.context_window), used when
	// models.dev does not have an entry for the model.
	ContextWindow int

	// DefaultReasoningLevel, when the service supports it, replaces the
	// service's own default reasoning level.
	DefaultReasoningLevel string

	// WebSearchEndpoint is the full URL of a generic POST web search endpoint
	// advertised by this model's source, if any.
	WebSearchEndpoint string
}

// Transcription models used for recordings: TranscriptionTextModel produces
// the canonical transcript, and TranscriptionDeepgramModel or, failing that,
// TranscriptionTimestampsModel the word and sentence timings.
const (
	TranscriptionTextModel       = "gpt-transcribe"
	TranscriptionDeepgramModel   = "nova-3"
	TranscriptionTimestampsModel = "whisper-1"
)

// TranscriptionModel is a known transcription route.
type TranscriptionModel struct {
	Model    string
	Endpoint string
	APIKey   string
	Source   string
	// FromCredentials marks a route derived from OpenAI credentials (env key
	// or gateway). Integration and custom routes take precedence over it.
	FromCredentials bool
	// Deepgram marks a route that speaks Deepgram's listen API rather than
	// OpenAI's transcription API.
	Deepgram bool
}

// Config holds runtime configuration for the Manager. Built-in models
// are passed in pre-materialized; custom models are loaded from DB.
type Config struct {
	// Models is the set of ready-to-use built-in models, in display order.
	Models []Built

	// TranscriptionModels are non-chat models discovered from integrations.
	TranscriptionModels []TranscriptionModel

	Logger *slog.Logger

	// DB holds custom models; optional.
	DB *db.DB

	// HTTPC is the shared HTTP client used to back custom models loaded
	// from DB. If nil, a default llmhttp client is created.
	HTTPC *http.Client
}

// --- Catalog ---------------------------------------------------------------

// All returns all available models in Shelley.
//
// Order is significant: it is the display order in the model picker and, when
// no default is configured, the first ready model is the default. Integrations
// supply their own ordered catalogs instead of using this order.
//
// Models are organized by "family" — the usual notion of a model lineage from
// one provider/trainer (the "Opus" line, the "GPT-5" line, and so on).
//
// Only the newest release in a family holds that family's flagship slot near
// the top of the list. Older releases in the same family are obviated by the
// newer one and drop into the secondary group lower down (they stay selectable,
// just deprioritized). A different family is never obviated by a higher-numbered
// release of another family, so each family keeps its own flagship slot.
//
// There is one surprising wrinkle: Opus <= 4.6 and Opus >= 4.7 are treated as
// two separate families even though both are "Opus". The reason is the
// tokenizer. Opus 4.7 introduced a new tokenizer (inherited by 4.8) that emits
// more tokens for the same text — the per-token rates are identical across 4.6,
// 4.7, and 4.8, but the same prompt costs more under 4.7/4.8. That difference is
// large enough that we keep 4.6 in its own flagship slot rather than letting it
// be obviated by 4.7/4.8.
//
// When adding a newer release of an existing family, put it in the family's
// flagship slot and move the prior release down into the secondary group.
// Claude Opus 5.6 and Sonnet 5.6 are on probation: they follow their 5.5
// releases, which stay the defaults, until they have proven themselves.
func All() []Model {
	return []Model{
		{
			ID: "claude-opus-5.5", Provider: ProviderAnthropic,
			Description: "Claude Opus 5.5", APIModelName: ant.Claude55Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-opus-5.6", Provider: ProviderAnthropic,
			Description: "Claude Opus 5.6", APIModelName: ant.Claude56Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-sonnet-5.5", Provider: ProviderAnthropic,
			Description: "Claude Sonnet 5.5", APIModelName: ant.Claude55Sonnet,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-sonnet-5.6", Provider: ProviderAnthropic,
			Description: "Claude Sonnet 5.6", APIModelName: ant.Claude56Sonnet,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-haiku-5.5", Provider: ProviderAnthropic,
			Description: "Claude Haiku 5.5", APIModelName: ant.Claude55Haiku,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-opus-5", Provider: ProviderAnthropic,
			Description: "Claude Opus 5", APIModelName: ant.Claude5Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-fable-5.2", Provider: ProviderAnthropic,
			Description: "Claude Fable 5.2", APIModelName: ant.ClaudeFable52,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-fable-5.1", Provider: ProviderAnthropic,
			Description: "Claude Fable 5.1", APIModelName: ant.ClaudeFable51,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-fable-5", Provider: ProviderAnthropic,
			Description: "Claude Fable 5", APIModelName: ant.ClaudeFable5,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "gpt-6.3-astra", Provider: ProviderOpenAI,
			Description: "GPT-6.3 Astra", APIModelName: oai.GPT63Astra.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT63Astra,
		},
		{
			ID: "gpt-6.2-astra", Provider: ProviderOpenAI,
			Description: "GPT-6.2 Astra", APIModelName: oai.GPT62Astra.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT62Astra,
		},
		{
			ID: "gpt-6.2-sol", Provider: ProviderOpenAI,
			Description: "GPT-6.2 Sol", APIModelName: oai.GPT62Sol.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT62Sol,
		},
		{
			ID: "gpt-6-astra", Provider: ProviderOpenAI,
			Description: "GPT-6 Astra", APIModelName: oai.GPT6Astra.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT6Astra,
		},
		{
			ID: "gpt-6.1-sol", Provider: ProviderOpenAI,
			Description: "GPT-6.1 Sol", APIModelName: oai.GPT61Sol.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT61Sol,
		},
		{
			ID: "gpt-6.1-terra", Provider: ProviderOpenAI,
			Description: "GPT-6.1 Terra", APIModelName: oai.GPT61Terra.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT61Terra,
		},
		{
			ID: "gpt-6-sol", Provider: ProviderOpenAI,
			Description: "GPT-6 Sol", APIModelName: oai.GPT6Sol.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT6Sol,
		},
		{
			ID: "gpt-6-luna", Provider: ProviderOpenAI,
			Description: "GPT-6 Luna", APIModelName: oai.GPT6Luna.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT6Luna,
		},
		{
			ID: "gpt-5.6-sol", Provider: ProviderOpenAI,
			Description: "GPT-5.6 Sol", APIModelName: oai.GPT56Sol.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT56Sol,
		},
		{
			ID: "gpt-5.6-terra", Provider: ProviderOpenAI,
			Description: "GPT-5.6 Terra", APIModelName: oai.GPT56Terra.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT56Terra,
		},
		{
			ID: "gpt-5.6-luna", Provider: ProviderOpenAI,
			Description: "GPT-5.6 Luna", APIModelName: oai.GPT56Luna.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT56Luna,
		},
		{
			ID: "gpt-5.5", Provider: ProviderOpenAI,
			Description: "GPT-5.5", APIModelName: oai.GPT55.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT55,
		},
		{
			ID: "glm-5.3-fireworks", Provider: ProviderFireworks,
			Description: "GLM-5.3 on Fireworks", APIModelName: oai.GLM53Fireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.GLM53Fireworks,
		},
		{
			ID: "glm-5.3-flash-fireworks", Provider: ProviderFireworks,
			Description: "GLM-5.3 Flash on Fireworks", APIModelName: oai.GLM53FlashFireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.GLM53FlashFireworks,
		},
		{
			ID: "gemini-4-neon", Provider: ProviderGemini,
			Description: "Gemini 4 Neon", APIModelName: "gemini-4-neon",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "gemini-helium", Provider: ProviderGemini,
			Description: "Gemini Helium", APIModelName: "gemini-helium",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "gemini-4-carbon", Provider: ProviderGemini,
			Description: "Gemini 4 Carbon", APIModelName: "gemini-4-carbon",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "grok-4.5", Provider: ProviderXAI,
			Description: "Grok 4.5", APIModelName: oai.Grok45.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultXAIBaseURL,
			OpenAI: oai.Grok45,
		},
		{
			ID: "kimi-k3-fireworks", Provider: ProviderFireworks,
			Description: "Kimi K3 on Fireworks", APIModelName: oai.KimiK3Fireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.KimiK3Fireworks,
		},
		{
			ID: "claude-opus-4.8", Provider: ProviderAnthropic,
			Description: "Claude Opus 4.8 (default)", APIModelName: ant.Claude48Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-opus-4.7", Provider: ProviderAnthropic,
			Description: "Claude Opus 4.7", APIModelName: ant.Claude47Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-opus-4.5", Provider: ProviderAnthropic,
			Description: "Claude Opus 4.5", APIModelName: ant.Claude45Opus,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-sonnet-5", Provider: ProviderAnthropic,
			Description: "Claude Sonnet 5", APIModelName: ant.Claude5Sonnet,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-sonnet-4.6", Provider: ProviderAnthropic,
			Description: "Claude Sonnet 4.6", APIModelName: ant.Claude46Sonnet,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "claude-haiku-4.5", Provider: ProviderAnthropic,
			Description: "Claude Haiku 4.5", APIModelName: ant.Claude45Haiku,
			APIType: APITypeAnthropicMessages, DefaultBaseURL: DefaultAnthropicBaseURL,
		},
		{
			ID: "gpt-5.4", Provider: ProviderOpenAI,
			Description: "GPT-5.4", APIModelName: oai.GPT54.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT54,
		},
		{
			ID: "gpt-5.4-mini", Provider: ProviderOpenAI,
			Description: "GPT-5.4 mini", APIModelName: oai.GPT54Mini.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT54Mini,
		},
		{
			ID: "gpt-5.4-nano", Provider: ProviderOpenAI,
			Description: "GPT-5.4 nano", APIModelName: oai.GPT54Nano.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT54Nano,
		},
		{
			ID: "gpt-5.3-codex", Provider: ProviderOpenAI,
			Description: "GPT-5.3 Codex", APIModelName: oai.GPT53Codex.ModelName,
			APIType: APITypeOpenAIResponses, DefaultBaseURL: DefaultOpenAIBaseURL,
			OpenAI: oai.GPT53Codex,
		},
		{
			ID: "gemini-4-hydrogen", Provider: ProviderGemini,
			Description: "Gemini 4 Hydrogen", APIModelName: "gemini-4-hydrogen",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "gemini-3.1-pro", Provider: ProviderGemini,
			Description: "Gemini 3.1 Pro", APIModelName: "gemini-3.1-pro-preview",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "gemini-3.8-flash", Provider: ProviderGemini,
			Description: "Gemini 3.8 Flash", APIModelName: "gemini-3.8-flash",
			APIType: APITypeGemini, DefaultBaseURL: DefaultGeminiBaseURL,
		},
		{
			ID: "deepseek-v4.1-flash-1214-fireworks", Provider: ProviderFireworks,
			Description: "DeepSeek V4.1 Flash 1214 on Fireworks", APIModelName: oai.DeepseekV41Flash1214Fireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.DeepseekV41Flash1214Fireworks,
		},
		{
			ID: "deepseek-v4.1-flash-1017-fireworks", Provider: ProviderFireworks,
			Description: "DeepSeek V4.1 Flash 1017 on Fireworks", APIModelName: oai.DeepseekV41Flash1017Fireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.DeepseekV41Flash1017Fireworks,
		},
		{
			ID: "deepseek-v4.1-flash-fireworks", Provider: ProviderFireworks,
			Description: "DeepSeek V4.1 Flash on Fireworks", APIModelName: oai.DeepseekV41FlashFireworks.ModelName,
			APIType: APITypeOpenAIChat, DefaultBaseURL: DefaultFireworksBaseURL,
			OpenAI: oai.DeepseekV41FlashFireworks,
		},
		{
			ID: "predictable", Provider: ProviderBuiltIn,
			Description:    "Deterministic test model (no API key)",
			APIType:        APITypeBuiltIn,
			DefaultBaseURL: "-",
		},
	}
}

// ByID returns the model with the given ID, or nil if not found.
func ByID(id string) *Model {
	for _, m := range All() {
		if m.ID == id {
			return &m
		}
	}
	return nil
}

// IDs returns all catalog model IDs.
func IDs() []string {
	models := All()
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	return ids
}

// Default returns the default catalog model.
func Default() Model {
	if m := ByID("claude-opus-4.8"); m != nil {
		return *m
	}
	return All()[0]
}

// --- Manager ---------------------------------------------------------------

// Manager owns the live set of LLM services for a Shelley server.
type Manager struct {
	mu       sync.RWMutex
	services map[string]serviceEntry
	// aliases maps built models' former IDs to their current ones.
	aliases             map[string]string
	modelOrder          []string
	transcriptionModels []TranscriptionModel
	logger              *slog.Logger
	db                  *db.DB
	httpc               *http.Client
	providersEnabled    bool
	chatGPT             *siwc.Manager
}

// GetWorkhorseService prefers a same-source workhorse, then configured built-in
// workhorses, then other cheap routes. It falls back to the conversation model once.
func (m *Manager) GetWorkhorseService(conversationModelID string) (llm.Service, error) {
	return m.getWorkhorseService(conversationModelID)
}

type serviceEntry struct {
	sourceID        string
	serviceRevision uint64
	service         llm.Service
	provider        Provider
	modelID         string
	aliases         []string
	mode            string
	source          string
	displayName     string
	releaseDate     string
	baseURL         string
	apiType         APIType
	// apiModelName is the wire model name used for models.dev lookups.
	apiModelName  string
	contextWindow int
	// defaultReasoning replaces the service's default reasoning level;
	// ThinkingLevelDefault keeps the service's own.
	defaultReasoning llm.ThinkingLevel

	webSearchEndpoint string
}

// ConfigInfo is an optional interface that services can implement to provide configuration details for logging
type ConfigInfo interface {
	ConfigDetails() map[string]string
}

// loggingService wraps an llm.Service with request/usage logging. For
// DB-backed custom models it also prefixes request errors with
// customModelErrorPrefix, so every caller can tell that the failing request
// went out with the custom model's own API key.
type loggingService struct {
	service     llm.Service
	logger      *slog.Logger
	modelID     string
	provider    Provider
	source      string
	sourceID    string
	displayName string
	baseURL     string
	// defaultReasoning is sent for requests at ThinkingLevelDefault.
	defaultReasoning llm.ThinkingLevel

	webSearchEndpoint string
}

// withDefaultReasoning returns request with ThinkingLevelDefault replaced by
// l.defaultReasoning, if any.
func (l *loggingService) withDefaultReasoning(request *llm.Request) *llm.Request {
	if l.defaultReasoning == llm.ThinkingLevelDefault || request.ThinkingLevel != llm.ThinkingLevelDefault {
		return request
	}
	r := *request
	r.ThinkingLevel = l.defaultReasoning
	return &r
}

func (l *loggingService) Do(ctx context.Context, request *llm.Request) (*llm.Response, error) {
	request = l.withDefaultReasoning(request)
	start := time.Now()
	ctx = llmhttp.WithModelID(ctx, l.modelID)
	ctx = llmhttp.WithProvider(ctx, string(l.provider))
	response, err := l.service.Do(ctx, request)
	durationSeconds := time.Since(start).Seconds()

	if err != nil {
		logAttrs := []any{"model", l.modelID, "duration_seconds", durationSeconds}
		if configProvider, ok := l.service.(ConfigInfo); ok {
			for k, v := range configProvider.ConfigDetails() {
				logAttrs = append(logAttrs, k, v)
			}
		}
		logAttrs = append(logAttrs, "error", err)
		l.logger.Error("LLM request failed", logAttrs...)
		if l.source == SourceCustomLabel && l.sourceID == "" {
			err = &llm.AnnotatedError{Note: customModelErrorPrefix(l.displayName, l.modelID, l.baseURL), Err: err}
		}
		return response, err
	}

	logAttrs := []any{"model", l.modelID, "duration_seconds", durationSeconds}
	if !response.Usage.IsZero() {
		logAttrs = append(
			logAttrs,
			"input_tokens", response.Usage.InputTokens,
			"output_tokens", response.Usage.OutputTokens,
		)
		if response.Usage.CacheCreationInputTokens > 0 {
			logAttrs = append(logAttrs, "cache_creation_input_tokens", response.Usage.CacheCreationInputTokens)
		}
		if response.Usage.CacheReadInputTokens > 0 {
			logAttrs = append(logAttrs, "cache_read_input_tokens", response.Usage.CacheReadInputTokens)
		}
	}
	l.logger.Info("LLM request completed", logAttrs...)
	if purpose := llm.PurposeFromContext(ctx); purpose != "" && !response.Usage.IsZero() {
		if collect := llm.UsageCollectorFromContext(ctx); collect != nil {
			usage := response.UsageWithMeta()
			if usage.Model == "" {
				usage.Model = l.modelID
			}
			collect(purpose, usage)
		}
	}
	return response, err
}

// customModelErrorPrefix names a custom model and where to change it. It never
// includes the model's API key.
func customModelErrorPrefix(displayName, modelID, baseURL string) string {
	host := baseURL
	if u, err := url.Parse(baseURL); err == nil && u.Host != "" {
		host = u.Host
	}
	return fmt.Sprintf("custom model %q (id %s, host %s) used its own API key; edit or remove it under Model → Add / Remove Models",
		displayName, modelID, host)
}

func (l *loggingService) CacheTTL() time.Duration { return llm.CacheTTL(l.service) }

func (l *loggingService) WarmCache(ctx context.Context, request *llm.Request) (llm.Usage, error) {
	request = l.withDefaultReasoning(request)
	ctx = llmhttp.WithModelID(ctx, l.modelID)
	ctx = llmhttp.WithProvider(ctx, string(l.provider))
	usage, err := llm.WarmCache(ctx, l.service, request)
	if err != nil {
		return usage, err
	}
	if usage.Model == "" {
		usage.Model = l.modelID
	}
	l.logger.Info("LLM prompt cache warmed", "model", l.modelID, "input_tokens", usage.InputTokens,
		"cache_read_input_tokens", usage.CacheReadInputTokens,
		"cache_creation_input_tokens", usage.CacheCreationInputTokens)
	return usage, nil
}

func (l *loggingService) Provider() string       { return l.service.Provider() }
func (l *loggingService) MaxImageDimension() int { return l.service.MaxImageDimension() }
func (l *loggingService) MaxImageBytes() int     { return l.service.MaxImageBytes() }

func (l *loggingService) PatchProfile() string { return llm.PatchProfile(l.service) }

func (l *loggingService) SupportsServerSideWebSearch() bool {
	type capable interface{ SupportsServerSideWebSearch() bool }
	if c, ok := l.service.(capable); ok {
		return c.SupportsServerSideWebSearch()
	}
	return false
}

func (l *loggingService) SupportsImages() bool { return l.service.SupportsImages() }
func (l *loggingService) SupportsReasoning() bool {
	return llm.SupportsReasoning(l.service)
}

func (l *loggingService) SupportedReasoningLevels() []llm.ThinkingLevel {
	return llm.SupportedReasoningLevels(l.service)
}

// DefaultReasoningLevel forwards the wrapped service's default reasoning level
// so the llm.DefaultReasoner assertion survives the logging wrapper.
func (l *loggingService) DefaultReasoningLevel() string {
	if l.defaultReasoning != llm.ThinkingLevelDefault {
		return l.defaultReasoning.Name()
	}
	return llm.ServiceDefaultReasoningLevel(l.service)
}

// WebSearchEndpoint returns the generic web search endpoint advertised by
// this model's source, if any.
func (l *loggingService) WebSearchEndpoint() string {
	return l.webSearchEndpoint
}

// NewManager registers the supplied built-in models, then loads custom
// models from cfg.DB.
func NewManager(cfg *Config) (*Manager, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	httpc := cfg.HTTPC
	if httpc == nil {
		httpc = llmhttp.NewClient(nil)
	}
	m := &Manager{
		services:            map[string]serviceEntry{},
		aliases:             map[string]string{},
		transcriptionModels: append([]TranscriptionModel(nil), cfg.TranscriptionModels...),
		logger:              logger,
		db:                  cfg.DB,
		httpc:               httpc,
	}

	m.registerBuiltModelsLocked(cfg.Models)

	if err := m.loadCustomModels(); err != nil {
		logger.Warn("Failed to load custom models", "error", err)
	}
	return m, nil
}

func (m *Manager) registerBuiltModelsLocked(built []Built) {
	for _, b := range built {
		dn := b.DisplayName
		if dn == "" {
			dn = b.ID
		}
		entry := serviceEntry{
			service:           b.Service,
			serviceRevision:   b.ServiceRevision,
			provider:          b.Provider,
			modelID:           b.ID,
			aliases:           b.Aliases,
			mode:              b.Mode,
			source:            b.Source,
			displayName:       dn,
			releaseDate:       b.ReleaseDate,
			baseURL:           b.BaseURL,
			apiType:           b.APIType,
			apiModelName:      b.APIModelName,
			contextWindow:     b.ContextWindow,
			webSearchEndpoint: b.WebSearchEndpoint,
		}
		if level := llm.ParseThinkingLevel(b.DefaultReasoningLevel); slices.Contains(llm.SupportedReasoningLevels(b.Service), level) {
			entry.defaultReasoning = level
		}
		m.services[b.ID] = entry
		m.modelOrder = append(m.modelOrder, b.ID)
		for _, alias := range b.Aliases {
			if _, ok := m.aliases[alias]; !ok {
				m.aliases[alias] = b.ID
			}
		}
		m.logger.Info("Registered model", "id", b.ID, "source", b.Source)
	}
}

func (m *Manager) customModelRows() ([]generated.Model, error) {
	if m.db == nil {
		return nil, nil
	}
	return m.db.GetModels(context.Background())
}

func (m *Manager) loadCustomModels() error {
	dbModels, err := m.customModelRows()
	if err != nil {
		return err
	}
	m.loadCustomModelsLocked(dbModels)
	return nil
}

func (m *Manager) loadCustomModelsLocked(dbModels []generated.Model) {
	for _, model := range dbModels {
		if _, exists := m.services[model.ModelID]; exists {
			continue
		}
		entry := m.customModelEntry(model)
		if entry.service == nil {
			continue
		}
		m.services[model.ModelID] = entry
		m.modelOrder = append(m.modelOrder, model.ModelID)
	}
}

func (m *Manager) customModelEntry(model generated.Model) serviceEntry {
	return serviceEntry{
		service:         m.createServiceFromModel(&model),
		serviceRevision: ConnectionRevision(model.ProviderType, model.Endpoint, model.ApiKey, model.ModelName),
		provider:        Provider(model.ProviderType),
		modelID:         model.ModelID,
		source:          SourceCustomLabel,
		displayName:     model.DisplayName,
		baseURL:         model.Endpoint,
		apiModelName:    model.ModelName,
	}
}

// RefreshCustomModels reloads custom models from the database. Call this
// after adding or removing custom models via the UI.
func (m *Manager) RefreshCustomModels() error {
	dbModels, err := m.customModelRows()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := append([]string(nil), m.modelOrder...)
	newOrder := make([]string, 0, len(m.modelOrder))
	for _, id := range m.modelOrder {
		entry, ok := m.services[id]
		if ok && (entry.sourceID != "" || entry.source != SourceCustomLabel) {
			newOrder = append(newOrder, id)
		} else {
			delete(m.services, id)
		}
	}
	m.modelOrder = newOrder
	m.loadCustomModelsLocked(dbModels)
	if m.providersEnabled {
		m.preserveProviderOrder(previous)
	}
	return nil
}

// RefreshBuiltModels replaces the non-custom models with a freshly discovered
// built-in/catalog set, then re-applies DB-backed custom models.
func (m *Manager) RefreshBuiltModels(built []Built) error {
	dbModels, err := m.customModelRows()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	previous := append([]string(nil), m.modelOrder...)
	saved := make(map[string]serviceEntry)
	for id, entry := range m.services {
		if entry.sourceID != "" {
			saved[id] = entry
		}
	}
	m.services = map[string]serviceEntry{}
	m.aliases = map[string]string{}
	m.modelOrder = nil
	m.registerBuiltModelsLocked(built)
	m.loadCustomModelsLocked(dbModels)
	for _, id := range previous {
		if entry, ok := saved[id]; ok {
			m.services[id] = entry
			m.modelOrder = append(m.modelOrder, id)
		}
	}
	return nil
}

// GetService returns the LLM service for modelID, wrapped with logging.
func (m *Manager) GetService(modelID string) (llm.Service, error) {
	entry, err := m.lookupService(modelID)
	if err != nil {
		return nil, err
	}
	return m.loggedService(entry), nil
}

// loggedService always wraps, even without a logger, so custom-model errors
// carry their prefix regardless of logging configuration.
func (m *Manager) loggedService(entry serviceEntry) llm.Service {
	return &loggingService{
		service:     entry.service,
		logger:      m.logger,
		modelID:     entry.modelID,
		provider:    entry.provider,
		source:      entry.source,
		sourceID:    entry.sourceID,
		displayName: entry.displayName,
		baseURL:     entry.baseURL,

		defaultReasoning:  entry.defaultReasoning,
		webSearchEndpoint: entry.webSearchEndpoint,
	}
}

func (m *Manager) GetAvailableModels() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]string, len(m.modelOrder))
	copy(result, m.modelOrder)
	byProvider := make(map[string][]string)
	for _, id := range result {
		if source := m.services[id].sourceID; source != "" {
			byProvider[source] = append(byProvider[source], id)
		}
	}
	for _, ids := range byProvider {
		slices.SortStableFunc(ids, func(a, b string) int {
			return cmp.Compare(m.services[b].releaseDate, m.services[a].releaseDate)
		})
	}
	for i, id := range result {
		if source := m.services[id].sourceID; source != "" {
			result[i] = byProvider[source][0]
			byProvider[source] = byProvider[source][1:]
		}
	}
	return result
}

// GetTranscriptionModels returns known routes for an exact wire model name.
func (m *Manager) GetTranscriptionModels(modelName string) ([]TranscriptionModel, error) {
	m.mu.RLock()
	var result []TranscriptionModel
	for _, model := range m.transcriptionModels {
		if model.Model == modelName {
			result = append(result, model)
		}
	}
	m.mu.RUnlock()

	dbModels, err := m.customModelRows()
	if err != nil {
		return nil, err
	}
	for _, model := range dbModels {
		if model.ModelName != modelName || (model.ProviderType != "openai" && model.ProviderType != "openai-responses") {
			continue
		}
		result = append(result, TranscriptionModel{
			Model:    model.ModelName,
			Endpoint: strings.TrimSuffix(model.Endpoint, "/") + "/audio/transcriptions",
			APIKey:   model.ApiKey,
			Source:   SourceCustomLabel,
		})
	}
	return result, nil
}

func (m *Manager) HasModel(modelID string) bool {
	_, err := m.lookupService(modelID)
	return err == nil
}

// ModelInfo contains display name, provider metadata, and release date for a model.
type ModelInfo struct {
	SourceID string
	// Aliases are former IDs that find this model (see Built.Aliases).
	Aliases     []string
	DisplayName string
	Provider    Provider
	Mode        string
	Source      string
	ReleaseDate string
	BaseURL     string
	APIType     string
	// APIModelName is the wire model name (e.g. "claude-opus-5"), for
	// models.dev lookups.
	APIModelName string
	// ContextWindow is the source-reported context window when models.dev
	// does not know the model.
	ContextWindow int
}

func (m *Manager) GetModelInfo(modelID string) *ModelInfo {
	m.mu.RLock()
	entry, ok := m.lookupListedLocked(modelID)
	// Only the aliases that find this model: not ones another model has as
	// its ID, or claimed first.
	var aliases []string
	for _, alias := range entry.aliases {
		if _, taken := m.services[alias]; !taken && m.aliases[alias] == entry.modelID {
			aliases = append(aliases, alias)
		}
	}
	m.mu.RUnlock()
	if !ok {
		var err error
		if entry, err = m.resolveProviderService(modelID); err != nil {
			return nil
		}
	}
	return &ModelInfo{SourceID: entry.sourceID, Aliases: aliases, DisplayName: entry.displayName, Provider: entry.provider, Mode: entry.mode, Source: entry.source, ReleaseDate: entry.releaseDate, BaseURL: entry.baseURL, APIType: string(entry.apiType), APIModelName: entry.apiModelName, ContextWindow: entry.contextWindow}
}

type reasoningMapping struct {
	level  llm.ThinkingLevel
	effort string
}

type reasoningService struct {
	disableWebSearch bool
	llm.Service
	supported     bool
	forceOff      bool
	levels        []llm.ThinkingLevel
	mapping       map[llm.ThinkingLevel]reasoningMapping
	defaultSource llm.ThinkingLevel
}

func (s *reasoningService) SupportsReasoning() bool { return s.supported }
func (s *reasoningService) PatchProfile() string    { return llm.PatchProfile(s.Service) }
func (s *reasoningService) SupportsServerSideWebSearch() bool {
	if s.disableWebSearch {
		return false
	}
	type capable interface{ SupportsServerSideWebSearch() bool }
	c, ok := s.Service.(capable)
	return ok && c.SupportsServerSideWebSearch()
}

func (s *reasoningService) SupportedReasoningLevels() []llm.ThinkingLevel {
	if len(s.levels) == 0 {
		return llm.SupportedReasoningLevels(s.Service)
	}
	return append([]llm.ThinkingLevel(nil), s.levels...)
}

type nativeGeminiService interface {
	llm.Service
	SupportsReasoning() bool
	SupportedReasoningLevels() []llm.ThinkingLevel
	SupportsThinkingOff() bool
}

func asNativeGemini(service llm.Service) (nativeGeminiService, bool) {
	switch s := service.(type) {
	case *gem.Service:
		return s, true
	case *gem.InteractionsService:
		return s, true
	default:
		return nil, false
	}
}

func (s *reasoningService) DefaultReasoningLevel() string {
	if s.forceOff {
		if native, ok := asNativeGemini(s.Service); ok && !native.SupportsThinkingOff() {
			return ""
		}
		return "off"
	}
	if mapped, ok := s.mapping[s.defaultSource]; ok {
		if mapped.level != llm.ThinkingLevelDefault {
			return mapped.level.Name()
		}
		return mapped.effort
	}
	return llm.ServiceDefaultReasoningLevel(s.Service)
}

func (s *reasoningService) Do(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	mapped, err := s.mapRequest(req)
	if err != nil {
		return nil, err
	}
	return s.Service.Do(ctx, mapped)
}

func (s *reasoningService) CacheTTL() time.Duration { return llm.CacheTTL(s.Service) }

// WarmCache maps req as Do does: reasoning effort is part of the cache key.
func (s *reasoningService) WarmCache(ctx context.Context, req *llm.Request) (llm.Usage, error) {
	mapped, err := s.mapRequest(req)
	if err != nil {
		return llm.Usage{}, err
	}
	return llm.WarmCache(ctx, s.Service, mapped)
}

func (s *reasoningService) mapRequest(req *llm.Request) (*llm.Request, error) {
	copyReq := *req
	if !s.supported {
		if s.forceOff {
			copyReq.ThinkingLevel = llm.ThinkingLevelOff
			if _, native := asNativeGemini(s.Service); native {
				copyReq.ReasoningEffort = ""
			}
		}
	} else if copyReq.ThinkingLevel == llm.ThinkingLevelDefault {
		if mapped, ok := s.mapping[s.defaultSource]; ok {
			copyReq.ThinkingLevel = mapped.level
			copyReq.ReasoningEffort = mapped.effort
		}
	} else if len(s.mapping) > 0 {
		mapped, ok := s.mapping[copyReq.ThinkingLevel]
		if !ok {
			return nil, fmt.Errorf("reasoning level %q is not supported by this model", copyReq.ThinkingLevel.Name())
		}
		copyReq.ThinkingLevel = mapped.level
		copyReq.ReasoningEffort = mapped.effort
	}
	return &copyReq, nil
}

func wrapReasoningService(service llm.Service, model *generated.Model) llm.Service {
	return WrapReasoningConfig(service, model.Endpoint, model.ModelName, model.ReasoningSupport, model.ReasoningMap)
}

// WrapReasoningConfig applies custom-model capability and level mapping.
func WrapReasoningConfig(service llm.Service, endpoint, modelName, support, rawMap string) llm.Service {
	supported := ResolveSupportsReasoning(endpoint, modelName, support)
	mapping, levels := parseReasoningMap(rawMap)
	forceOff := !supported
	if native, ok := asNativeGemini(service); ok {
		// A full identity map inherits native controls, not every generic level.
		identity := true
		for level := llm.ThinkingLevelOff; level <= llm.ThinkingLevelMax; level++ {
			mapped, exists := mapping[level]
			if !exists || mapped.level != level || mapped.effort != "" {
				identity = false
				break
			}
		}
		if identity {
			mapping, levels = nil, nil
		}
		if len(native.SupportedReasoningLevels()) == 0 {
			for level, mapped := range mapping {
				if mapped.effort == "" && mapped.level != llm.ThinkingLevelDefault {
					mapped.effort = mapped.level.Name()
					mapping[level] = mapped
				}
			}
		}
		if support == "" || support == "auto" {
			supported = native.SupportsReasoning() || len(mapping) > 0
			// Unknown controls do not mean the model can disable thinking.
			forceOff = false
		}
	}
	defaultSource := llm.ParseThinkingLevel(llm.ServiceDefaultReasoningLevel(service))
	return &reasoningService{Service: service, supported: supported, forceOff: forceOff, levels: levels, mapping: mapping, defaultSource: defaultSource}
}

func parseReasoningMap(raw string) (map[llm.ThinkingLevel]reasoningMapping, []llm.ThinkingLevel) {
	if raw == "" {
		return nil, nil
	}
	var values map[string]string
	if err := json.Unmarshal([]byte(raw), &values); err != nil {
		return nil, nil
	}
	mapping := make(map[llm.ThinkingLevel]reasoningMapping, len(values))
	levels := make([]llm.ThinkingLevel, 0, len(values))
	for _, level := range []llm.ThinkingLevel{llm.ThinkingLevelOff, llm.ThinkingLevelMinimal, llm.ThinkingLevelLow, llm.ThinkingLevelMedium, llm.ThinkingLevelHigh, llm.ThinkingLevelXHigh, llm.ThinkingLevelMax} {
		mappedName, ok := values[level.Name()]
		if !ok || mappedName == "" {
			continue
		}
		mapped := llm.ParseThinkingLevel(mappedName)
		if mapped == llm.ThinkingLevelDefault && mappedName != "default" {
			// Preserve the generic level as a safe fallback for providers that do
			// not consume verbatim efforts; providers that do consume it use effort.
			mapping[level] = reasoningMapping{level: level, effort: mappedName}
		} else {
			mapping[level] = reasoningMapping{level: mapped}
		}
		levels = append(levels, level)
	}
	return mapping, levels
}

// createServiceFromModel creates an LLM service from a database model configuration.
func (m *Manager) createServiceFromModel(model *generated.Model) llm.Service {
	service := NewCustomModelService(model, m.httpc)
	if service == nil {
		m.logger.Error("Unknown provider type for model", "model_id", model.ModelID, "provider_type", model.ProviderType)
	}
	return service
}

// NewCustomModelService builds the LLM service for a custom model
// configuration, or returns nil for an unknown provider type. A nil httpc
// uses the provider's default client.
func NewCustomModelService(model *generated.Model, httpc *http.Client) llm.Service {
	cfg, ok := customServiceConfig(model, httpc)
	if !ok {
		return nil
	}
	return wrapReasoningService(NewService(cfg), model)
}

// ResolveSupportsImages turns a stored image_support value ("auto"|"yes"|"no")
// into a SupportsImages bool. "auto" is resolved from the model's endpoint URL
// and name; unknown models default to allowing images.
func ResolveSupportsImages(endpoint, modelName, imageSupport string) bool {
	return resolveSupport(imageSupport, func() (bool, bool) { return modelsdev.LookupImageSupport(endpoint, modelName) })
}

// ResolveSupportsReasoning turns a stored reasoning_support value
// ("auto"|"yes"|"no") into a capability boolean. Unknown models default to
// supporting reasoning so custom endpoints remain configurable.
func ResolveSupportsReasoning(endpoint, modelName, reasoningSupport string) bool {
	return resolveSupport(reasoningSupport, func() (bool, bool) { return modelsdev.LookupReasoningSupport(endpoint, modelName) })
}

// resolveSupport resolves a stored "auto"|"yes"|"no" capability; "auto"
// asks lookup, and anything lookup doesn't know counts as supported.
func resolveSupport(setting string, lookup func() (supported, found bool)) bool {
	switch setting {
	case "no":
		return false
	case "auto", "":
		supported, found := lookup()
		return supported || !found
	default:
		return true
	}
}
