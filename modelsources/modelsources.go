// Package modelsources composes built-in Shelley models from credential
// origins (exe.dev LLM integrations, the exe.dev gateway, provider env
// vars, and the predictable test service) and materializes them into a
// flat []models.Built that the server can register directly.
package modelsources

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"shelley.exe.dev/exeenv"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/models"
	"shelley.exe.dev/models/modelsdev"
)

// providerConn is the connection configuration for one upstream provider
// reachable from a single Source.
//
// `baseURL` is a BARE origin/prefix (e.g. "https://llm.int.exe.xyz")
// with NO API-protocol path on it. The per-API-type service factory in
// models.Model.Build appends "/v1", "/v1/messages", "/v1beta", etc. so
// sources never have to encode protocol details. Empty falls back to
// the catalog's DefaultBaseURL, which is also a bare origin.
type providerConn struct {
	baseURL string
	apiKey  string // "implicit" when credentials are injected at the network edge
}

// Source is one origin from which built-in Shelley models can be
// materialized into the server's Manager. Sources are evaluated in
// order; the first to claim an ID wins.
type Source struct {
	// label is the default human-readable origin shown in the UI.
	label string

	// idSuffix is appended to each materialized model ID (e.g. "@llm2")
	// to disambiguate when multiple sources serve overlapping models.
	idSuffix string

	// providers is the per-provider connection config. A nil entry means
	// this source does not serve that provider.
	providers map[models.Provider]*providerConn

	// providerLabels overrides label on a per-provider basis (used for
	// the env source where each provider has its own env-var name).
	providerLabels map[models.Provider]string

	// integration is set only for exe.dev LLM integrations, whose
	// models.json catalog is authoritative instead of Shelley's catalog.
	integration *LLMIntegrationConfig
}

// WithoutProvider returns s without the models an integration serves from p.
func (s Source) WithoutProvider(p models.Provider) Source {
	if s.integration != nil {
		integ := *s.integration
		integ.Models = slices.DeleteFunc(slices.Clone(integ.Models), func(m IntegrationModel) bool { return m.provider() == p })
		s.integration = &integ
	}
	return s
}

func (s *Source) labelFor(p models.Provider) string {
	if l, ok := s.providerLabels[p]; ok {
		return l
	}
	return s.label
}

// Predictable returns a Source that materializes only the predictable
// test model. Always safe to include in any deployment.
func Predictable() Source {
	return Source{
		label:     "builtin",
		providers: map[models.Provider]*providerConn{models.ProviderBuiltIn: {}},
	}
}

// Gateway returns a Source for the exe.dev gateway, which serves Anthropic,
// OpenAI, Fireworks, xAI, and Gemini. Any non-empty explicit per-provider key
// overrides the gateway's implicit credential; a Gemini key goes straight to
// Google, since the gateway only uses its own.
func Gateway(gatewayURL, anthropicKey, openAIKey, geminiKey, fireworksKey string) Source {
	key := func(k string) string {
		if k != "" {
			return k
		}
		return "implicit"
	}
	gemini := &providerConn{baseURL: gatewayURL + "/google", apiKey: "implicit"}
	if geminiKey != "" {
		gemini = &providerConn{apiKey: geminiKey}
	}
	return Source{
		label: "exe.dev gateway",
		providers: map[models.Provider]*providerConn{
			models.ProviderAnthropic: {baseURL: gatewayURL + "/anthropic", apiKey: key(anthropicKey)},
			models.ProviderOpenAI:    {baseURL: gatewayURL + "/openai", apiKey: key(openAIKey)},
			models.ProviderFireworks: {baseURL: gatewayURL + "/fireworks/inference", apiKey: key(fireworksKey)},
			// xAI is served by the gateway with an implicit (edge-injected)
			// credential only. Direct XAI_API_KEY env support was removed.
			models.ProviderXAI:    {baseURL: gatewayURL + "/xai", apiKey: "implicit"},
			models.ProviderGemini: gemini,
		},
		providerLabels: explicitEnvLabels(anthropicKey, openAIKey, geminiKey, fireworksKey),
	}
}

// Env returns a Source for direct-to-provider env-var credentials. Only
// providers with a non-empty key are included.
//
// DEPRECATED: Per-provider env-var model credentials are frozen. Do NOT add
// new providers here. New models should be served through the exe.dev LLM
// gateway or an exe.dev LLM integration (or added as DB-backed custom
// models) rather than a new direct env-var credential. The one exception is
// transcription: an OpenAI key also serves recordings (see
// TranscriptionModels).
func Env(anthropicKey, openAIKey, geminiKey, fireworksKey string) Source {
	prov := map[models.Provider]*providerConn{}
	labels := map[models.Provider]string{}
	add := func(p models.Provider, k, env string) {
		if k == "" {
			return
		}
		prov[p] = &providerConn{apiKey: k}
		labels[p] = "$" + env
	}
	add(models.ProviderAnthropic, anthropicKey, "ANTHROPIC_API_KEY")
	add(models.ProviderOpenAI, openAIKey, "OPENAI_API_KEY")
	add(models.ProviderGemini, geminiKey, "GEMINI_API_KEY")
	add(models.ProviderFireworks, fireworksKey, "FIREWORKS_API_KEY")
	return Source{label: "env", providers: prov, providerLabels: labels}
}

// LLMIntegration returns a Source backed by one exe.dev "llm"
// integration. idSuffix, when non-empty, is appended to each
// materialized model ID to disambiguate multiple integrations.
func LLMIntegration(integ *LLMIntegrationConfig, idSuffix string) Source {
	return Source{
		label:       integ.Host,
		idSuffix:    idSuffix,
		integration: integ,
	}
}

// explicitEnvLabels returns providerLabels that overlay env-var-style
// labels on top of a gateway source for any provider whose key was set
// explicitly.
func explicitEnvLabels(anthropic, openAI, gemini, fireworks string) map[models.Provider]string {
	labels := map[models.Provider]string{}
	if anthropic != "" {
		labels[models.ProviderAnthropic] = "$ANTHROPIC_API_KEY"
	}
	if openAI != "" {
		labels[models.ProviderOpenAI] = "$OPENAI_API_KEY"
	}
	if gemini != "" {
		labels[models.ProviderGemini] = "$GEMINI_API_KEY"
	}
	if fireworks != "" {
		labels[models.ProviderFireworks] = "$FIREWORKS_API_KEY"
	}
	return labels
}

func modelReleaseDate(endpoint, modelName string) string {
	date, _ := modelsdev.LookupReleaseDate(endpoint, modelName)
	return date
}

func integrationSourceLabel(host string, provider models.Provider) string {
	switch provider {
	case "", models.ProviderOpenAI, models.ProviderAnthropic, models.ProviderFireworks, models.ProviderGemini, models.ProviderXAI, models.ProviderBuiltIn:
		return host
	default:
		return host + " (" + string(provider) + ")"
	}
}

// Build walks the catalog × sources and produces ready-to-use
// models.Built values. Order: each Source in turn (preserving catalog
// order within), first to claim an ID wins.
func Build(catalog []models.Model, sources []Source, httpc *http.Client, logger *slog.Logger) []models.Built {
	if logger == nil {
		logger = slog.Default()
	}
	if httpc == nil {
		httpc = llmhttp.NewClient(nil)
	}
	var out []models.Built
	seen := map[string]bool{}
	reservedIDs := nonIntegrationModelIDs(catalog, sources)
	shortIDCounts := integrationShortIDCounts(catalog, sources)
	suffixes := map[string]bool{}
	for _, src := range sources {
		if src.integration != nil {
			suffixes[src.idSuffix] = true
		}
	}
	for _, src := range sources {
		if src.integration != nil {
			nameTaken := src.idSuffix == "" && suffixes["@"+src.integration.Name]
			ids, aliases := integrationModelIDs(catalog, src.integration, src.idSuffix, shortIDCounts, reservedIDs, seen, nameTaken)
			for i, m := range src.integration.Models {
				id := ids[i]
				if m.ID == "" || seen[id] {
					continue
				}
				apiType, svc, ok := buildIntegrationService(catalog, m, src.integration.URL, httpc)
				if !ok {
					continue
				}
				seen[id] = true
				var reasoning string
				if m.ID == src.integration.PreferredModel {
					reasoning = src.integration.PreferredReasoning
				}
				var revExtra []string
				if src.integration.WebSearchEndpoint != "" {
					revExtra = []string{"web_search=" + src.integration.WebSearchEndpoint}
				}
				out = append(out, models.Built{
					ID:              id,
					Aliases:         aliases[i],
					DisplayName:     id,
					Provider:        m.provider(),
					Mode:            m.ExeDev.Mode,
					Source:          integrationSourceLabel(src.label, m.provider()),
					ReleaseDate:     modelReleaseDate(src.integration.URL, m.apiModelName()),
					Service:         svc,
					ServiceRevision: models.ConnectionRevision(string(apiType), src.integration.URL, "implicit", m.apiModelName(), revExtra...),
					APIType:         apiType,
					BaseURL:         src.integration.URL,
					APIModelName:    m.apiModelName(),
					ContextWindow:   m.contextWindow(),

					DefaultReasoningLevel: reasoning,
					WebSearchEndpoint:     src.integration.WebSearchEndpoint,
				})
				logger.Debug("Materialized integration model", "id", id, "source", src.label)
			}
			continue
		}
		for _, m := range catalog {
			conn := src.providers[m.Provider]
			if conn == nil {
				continue
			}
			id := m.ID + src.idSuffix
			if seen[id] {
				continue
			}
			seen[id] = true
			svc := m.Build(conn.baseURL, conn.apiKey, httpc)
			label := src.labelFor(m.Provider)
			baseURL := conn.baseURL
			if baseURL == "" {
				baseURL = m.DefaultBaseURL
			}
			out = append(out, models.Built{
				ID:              id,
				DisplayName:     id,
				Provider:        m.Provider,
				Source:          label,
				ReleaseDate:     modelReleaseDate(baseURL, m.APIModelName),
				Service:         svc,
				ServiceRevision: models.ConnectionRevision(string(m.APIType), baseURL, conn.apiKey, m.APIModelName),
				APIType:         m.APIType,
				BaseURL:         baseURL,
				APIModelName:    m.APIModelName,
			})
			logger.Debug("Materialized model", "id", id, "source", label)
		}
	}
	return out
}

// TranscriptionModels returns the audio transcription routes the sources
// serve: those advertised by discovered LLM integrations (OpenAI-compatible
// and Deepgram), plus Shelley's transcription models for any other source
// with an OpenAI credential.
func TranscriptionModels(sources []Source) []models.TranscriptionModel {
	var out []models.TranscriptionModel
	for _, src := range sources {
		if src.integration != nil {
			base := strings.TrimSuffix(src.integration.URL, "/")
			for _, model := range src.integration.TranscriptionModels {
				route := models.TranscriptionModel{
					Model:    model.apiModelName(),
					Endpoint: base + "/v1/audio/transcriptions",
					Source:   src.integration.Host,
				}
				if slices.Contains(model.APIs, "deepgram_listen") {
					route.Endpoint = base + "/deepgram/v1/listen"
					route.Deepgram = true
				}
				out = append(out, route)
			}
			continue
		}
		conn := src.providers[models.ProviderOpenAI]
		if conn == nil {
			continue
		}
		baseURL := cmp.Or(conn.baseURL, models.DefaultOpenAIBaseURL)
		for _, name := range []string{models.TranscriptionTextModel, models.TranscriptionTimestampsModel} {
			out = append(out, models.TranscriptionModel{
				Model:           name,
				Endpoint:        baseURL + "/v1/audio/transcriptions",
				APIKey:          conn.apiKey,
				Source:          src.labelFor(models.ProviderOpenAI),
				FromCredentials: true,
			})
		}
	}
	return out
}

func nonIntegrationModelIDs(catalog []models.Model, sources []Source) map[string]bool {
	ids := map[string]bool{}
	for _, src := range sources {
		if src.integration != nil {
			continue
		}
		for _, model := range catalog {
			if src.providers[model.Provider] != nil {
				ids[model.ID+src.idSuffix] = true
			}
		}
	}
	return ids
}

// integrationShortIDCounts counts the integrations' models by short ID (see
// integrationModelIDs). Integrations that share a name share its suffix, so
// they count together; others don't.
func integrationShortIDCounts(catalog []models.Model, sources []Source) map[string]int {
	counts := map[string]int{}
	for _, src := range sources {
		if src.integration == nil {
			continue
		}
		for _, model := range src.integration.Models {
			if model.ID == "" || model.apiModelName() == "" || !integrationModelSupportedByShelley(model) {
				continue
			}
			candidate, _ := integrationModelIDCandidate(catalog, model)
			counts[candidate+src.idSuffix]++
		}
	}
	return counts
}

// integrationModelIDs names each model by its catalog ID, or else by its
// integration ID without the provider prefix unless that is ambiguous among
// the integrations sharing its suffix, or taken. Other integrations don't
// count, so IDs hold as they come and go.
//
// aliases are the IDs a model had under earlier rules, which conversations may
// have saved: "<provider>/<id>@<name>" from when another integration shared
// the short one and, for the primary integration (no suffix), the "@<name>"
// forms from when another integration was primary. A bare provider-prefixed
// ID belonged to whichever integration sorted first, which may not be this
// one, so it gets none. "@<name>" doesn't tell a personal integration from a
// team one of that name, so with nameTaken (another integration attached has
// that suffix) it's theirs.
func integrationModelIDs(catalog []models.Model, integ *LLMIntegrationConfig, idSuffix string, shortIDCounts map[string]int, reservedIDs, seen map[string]bool, nameTaken bool) (ids []string, aliases [][]string) {
	integrationModels := integ.Models
	candidates := make([]string, len(integrationModels))
	catalogMatches := make([]bool, len(integrationModels))
	for i, model := range integrationModels {
		if model.ID == "" || model.apiModelName() == "" || !integrationModelSupportedByShelley(model) {
			continue
		}
		candidates[i], catalogMatches[i] = integrationModelIDCandidate(catalog, model)
	}

	ids = make([]string, len(integrationModels))
	aliases = make([][]string, len(integrationModels))
	for i, model := range integrationModels {
		candidate := candidates[i]
		if candidate == "" {
			continue
		}
		shortID := candidate + idSuffix
		bases := []string{candidate}
		if !catalogMatches[i] && model.ID != candidate {
			if shortIDCounts[shortID] > 1 || reservedIDs[shortID] || seen[shortID] {
				bases[0] = model.ID
			} else {
				bases = append(bases, model.ID)
			}
		}
		ids[i] = bases[0] + idSuffix
		if len(bases) > 1 && idSuffix != "" {
			aliases[i] = append(aliases[i], bases[1]+idSuffix)
		}
		if idSuffix == "" && !nameTaken {
			for _, base := range bases {
				aliases[i] = append(aliases[i], base+"@"+integ.Name)
			}
		}
	}
	return ids, aliases
}

func integrationModelIDCandidate(catalog []models.Model, model IntegrationModel) (string, bool) {
	if catalogModel, ok := compatibleCatalogModel(catalog, model); ok {
		return catalogModel.ID, true
	}
	return providerStrippedIntegrationID(model.ID), false
}

func providerStrippedIntegrationID(id string) string {
	_, candidate, ok := strings.Cut(id, "/")
	if !ok || candidate == "" {
		return id
	}
	return candidate
}

func buildIntegrationService(catalog []models.Model, model IntegrationModel, baseURL string, httpc *http.Client) (models.APIType, llm.Service, bool) {
	api, service, ok := newIntegrationService(catalog, model, baseURL, httpc)
	if !ok {
		return "", nil, false
	}
	// Each (model, integration URL) gets its own service and its own controls.
	if caps := model.reasoningOverride(); caps != nil {
		configurable, ok := service.(interface {
			SetReasoningOverride(*modelsdev.ReasoningCapabilities)
		})
		if !ok {
			slog.Warn("Integration service cannot configure reasoning", "model", model.ID)
			return "", nil, false
		}
		configurable.SetReasoningOverride(caps)
	}
	return api, service, true
}

func newIntegrationService(catalog []models.Model, model IntegrationModel, baseURL string, httpc *http.Client) (models.APIType, llm.Service, bool) {
	modelName := model.apiModelName()
	if modelName == "" {
		return "", nil, false
	}
	if model.provider() == models.ProviderGemini {
		baseURL += "/google"
	}
	catalogModel, hasCatalog := compatibleCatalogModel(catalog, model)
	override, hasOverride := integrationUpstreamAPIType(model)
	// Catalog Build stays unless an explicit protocol override disagrees.
	// ID matching ignores that override so published ids do not change.
	if hasCatalog && (!hasOverride || catalogModel.APIType == override) {
		return catalogModel.APIType, catalogModel.Build(baseURL, "implicit", httpc), true
	}
	apiType, ok := integrationAPIType(model)
	if !ok {
		return "", nil, false
	}
	// Non-catalog models: the integration publishes the vendor and image
	// support; only a first-party Anthropic backend gets thinking binding.
	return apiType, models.NewService(models.ServiceConfig{
		APIType: apiType, URL: models.APIEndpoint(apiType, baseURL), APIKey: "implicit", HTTPC: httpc,
		Model: modelName, SupportsImages: model.supportsImages(baseURL, apiType),
		ProviderName: model.Provider, ThinkingBinding: model.Provider == "anthropic",
		MaxTokens: model.maxOutputTokens(),
	}), true
}

// compatibleCatalogModel matches provider and native name only.
// upstream.api_type chooses the client later and must not rename the published id.
func compatibleCatalogModel(catalog []models.Model, integrationModel IntegrationModel) (models.Model, bool) {
	modelName := integrationModel.apiModelName()
	for _, catalogModel := range catalog {
		if catalogModel.Provider == integrationModel.provider() &&
			catalogModel.APIModelName == modelName &&
			integrationAdvertisesAPI(integrationModel, catalogModel.APIType) {
			return catalogModel, true
		}
	}
	return models.Model{}, false
}

func integrationAdvertisesAPI(model IntegrationModel, apiType models.APIType) bool {
	var api string
	switch apiType {
	case models.APITypeAnthropicMessages:
		api = "anthropic_messages"
	case models.APITypeOpenAIResponses:
		api = "openai_responses"
	case models.APITypeOpenAIChat:
		api = "openai_chat"
	case models.APITypeGemini:
		api = "gemini_generate_content"
	default:
		return false
	}
	return slices.Contains(model.APIs, api)
}

// integrationUpstreamAPIType honors an explicit upstream protocol only when
// Shelley supports it and the integration advertises that API. A proxy may
// advertise every API globally while each native model only accepts one.
func integrationUpstreamAPIType(model IntegrationModel) (models.APIType, bool) {
	if model.Upstream == nil {
		return "", false
	}
	apiType := models.APIType(model.Upstream.APIType)
	return apiType, integrationAdvertisesAPI(model, apiType)
}

// integrationAPIType picks the endpoint's explicit upstream protocol first.
// Fireworks exposes reasoning_content through Chat Completions.
func integrationAPIType(model IntegrationModel) (models.APIType, bool) {
	if apiType, ok := integrationUpstreamAPIType(model); ok {
		return apiType, true
	}
	if model.provider() == models.ProviderFireworks && integrationAdvertisesAPI(model, models.APITypeOpenAIChat) {
		return models.APITypeOpenAIChat, true
	}
	if slices.Contains(model.APIs, "openai_responses") {
		return models.APITypeOpenAIResponses, true
	}
	if slices.Contains(model.APIs, "openai_chat") {
		return models.APITypeOpenAIChat, true
	}
	if slices.Contains(model.APIs, "anthropic_messages") {
		return models.APITypeAnthropicMessages, true
	}
	if slices.Contains(model.APIs, "gemini_generate_content") {
		return models.APITypeGemini, true
	}
	return "", false
}

// --- exe.dev LLM integration discovery ------------------------------------

// integrationDiscoveryTimeout bounds each HTTP call made during exe.dev
// integration discovery. Generous so a slow upstream during models.json
// can't silently drop the integration.
const integrationDiscoveryTimeout = 30 * time.Second

// onExeDev is replaced in tests.
var onExeDev = exeenv.OnExeDev

// IntegrationModel is one entry from an LLM integration's models.json catalog.
type IntegrationModel struct {
	ID           string                       `json:"id"`
	Provider     string                       `json:"provider,omitempty"`
	NativeID     string                       `json:"native_id,omitempty"`
	APIs         []string                     `json:"apis,omitempty"`
	Architecture IntegrationModelArchitecture `json:"architecture,omitempty"`
	Limits       *IntegrationModelLimits      `json:"limits,omitempty"`

	ExeDev   IntegrationModelExeDev    `json:"exe_dev"`
	Upstream *IntegrationModelUpstream `json:"upstream,omitempty"`
}

type IntegrationModelLimits struct {
	ContextWindow   int `json:"context_window,omitempty"`
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
}

func (m IntegrationModel) contextWindow() int {
	if m.Limits == nil || m.Limits.ContextWindow <= 0 {
		return 0
	}
	return m.Limits.ContextWindow
}

func (m IntegrationModel) maxOutputTokens() int {
	if m.Limits == nil || m.Limits.MaxOutputTokens <= 0 {
		return 0
	}
	return m.Limits.MaxOutputTokens
}

type IntegrationModelExeDev struct {
	Mode string `json:"mode"`
}

// IntegrationModelUpstream describes one model's controls at the integration's
// endpoint. It applies neither to other models there nor to this model elsewhere.
type IntegrationModelUpstream struct {
	APIType           string   `json:"api_type,omitempty"`
	SupportsReasoning *bool    `json:"supports_reasoning,omitempty"`
	ReasoningLevels   []string `json:"reasoning_levels,omitempty"`
}

func (m IntegrationModel) reasoningOverride() *modelsdev.ReasoningCapabilities {
	u := m.Upstream
	if u == nil {
		return nil
	}
	if u.SupportsReasoning != nil && !*u.SupportsReasoning {
		return &modelsdev.ReasoningCapabilities{}
	}
	// Support alone does not specify controls. Keep the catalog's Build,
	// defaults, and capability lookup untouched unless levels are explicit.
	if u.ReasoningLevels == nil {
		return nil
	}
	caps := &modelsdev.ReasoningCapabilities{}
	for _, name := range u.ReasoningLevels {
		level := llm.ParseThinkingLevel(name)
		// Fail closed only for an explicit unsupported effort protocol.
		if level == llm.ThinkingLevelDefault || level.Name() != name {
			slog.Warn("Unsupported integration reasoning controls", "model", m.ID, "levels", u.ReasoningLevels)
			return &modelsdev.ReasoningCapabilities{}
		}
		if !slices.Contains(caps.Levels, level) {
			caps.Levels = append(caps.Levels, level)
		}
	}
	slices.Sort(caps.Levels)
	caps.Supported = len(caps.Levels) > 0
	return caps
}

type IntegrationModelArchitecture struct {
	InputModalities []string `json:"input_modalities,omitempty"`
}

// provider maps the integration's provider ID to Shelley's. exe.dev calls the
// Gemini API's provider "google"; integrations serve it under /google.
func (m IntegrationModel) provider() models.Provider {
	if m.Provider == "google" {
		return models.ProviderGemini
	}
	return models.Provider(m.Provider)
}

func (m IntegrationModel) apiModelName() string {
	if m.NativeID != "" {
		return m.NativeID
	}
	return m.ID
}

func (m IntegrationModel) supportsImages(baseURL string, apiType models.APIType) bool {
	if slices.Contains(m.Architecture.InputModalities, "image") {
		return true
	}
	// The integration can report text only for Fireworks vision models.
	if baseURL != "https://llm.int.exe.xyz" || apiType != models.APITypeOpenAIChat ||
		m.provider() != models.ProviderFireworks || m.NativeID == "" {
		return false
	}
	// Verified image input on this route despite both catalogs listing text only.
	if m.NativeID == "accounts/fireworks/models/qwen3p8-2p4t-a95b" {
		return true
	}
	model, ok := modelsdev.LookupProviderModel(models.DefaultFireworksBaseURL, m.NativeID)
	return ok && model.Images
}

// LLMIntegrationConfig describes one exe.dev "llm" integration that
// proxies requests to upstream LLM providers using credentials injected
// at the network edge.
type LLMIntegrationConfig struct {
	// Name is the integration name (e.g. "llm").
	Name string

	// Primary marks the integration whose models get bare IDs: llm, or with
	// none attached, the first by name. The rest get "@<name>".
	Primary bool

	// Host is the integration hostname (e.g. "llm.int.exe.xyz"), shown
	// to users in source labels.
	Host string

	// URL is the integration base URL (no trailing slash, no path).
	URL string

	// Models is the set of models the integration serves, in the order
	// returned by models.json.
	Models []IntegrationModel

	// TranscriptionModels are audio models advertised through the OpenAI
	// transcription API or Deepgram's listen API. They are not materialized
	// as chat services.
	TranscriptionModels []IntegrationModel

	// PreferredModel is the catalog ID of the account's preferred model, and
	// PreferredReasoning its default reasoning level; "" or "auto" when unset.
	PreferredModel     string
	PreferredReasoning string

	// WebSearchEndpoint is the full URL of the generic POST web search
	// endpoint advertised by the integration's /models.json, if any.
	WebSearchEndpoint string
}

// LLMIntegrationDiscoveryResult distinguishes "no LLM integration was found"
// from "an LLM integration exists, but none produced a usable catalog."
// Callers use Found to avoid falling back to the gateway when a VM has an
// explicit LLM integration attached.
type LLMIntegrationDiscoveryResult struct {
	Found        bool
	Integrations []*LLMIntegrationConfig
	Incomplete   bool
	// Unverified holds attached integrations whose catalogs could not be read.
	Unverified []*LLMIntegrationConfig
	// ReflectionFailed means the attachment list itself could not be verified.
	ReflectionFailed bool
	DeniedURLs       []string
}

type reflectionIntegration struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Team bool   `json:"team,omitempty"`
}

func (i reflectionIntegration) host(env exeenv.Environment) string {
	return env.IntegrationHost(i.Name, i.Team)
}

type reflectionIntegrationsResponse struct {
	Integrations []reflectionIntegration `json:"integrations"`
}

type integrationWebSearch struct {
	Endpoint string `json:"endpoint,omitempty"`
}

type llmIntegrationModelCatalog struct {
	SchemaVersion      int                   `json:"schema_version"`
	Models             []IntegrationModel    `json:"models"`
	PreferredModel     string                `json:"preferred_model"`
	PreferredReasoning string                `json:"preferred_reasoning"`
	WebSearch          *integrationWebSearch `json:"web_search,omitempty"`
}

// DiscoverLLMIntegrations looks up every integration of type "llm" via
// the reflection endpoint and returns the resolved configs: llm first, then
// by name, with the first attached marked Primary. When the reflection request fails on an exe.dev VM, discovery tries the
// default personal "llm" integration directly. An integration whose
// models.json fetch fails is logged and skipped; other integrations are still
// returned.
func DiscoverLLMIntegrations(ctx context.Context, httpc *http.Client, logger *slog.Logger) LLMIntegrationDiscoveryResult {
	if logger == nil {
		logger = slog.Default()
	}
	if !onExeDev() {
		return LLMIntegrationDiscoveryResult{}
	}
	env, err := exeenv.Current()
	if err != nil {
		logger.Warn("LLM integration discovery: environment detection failed", "error", err)
		return LLMIntegrationDiscoveryResult{Incomplete: true, ReflectionFailed: true}
	}
	return discoverLLMIntegrations(ctx, httpc, logger, env)
}

func discoverLLMIntegrations(ctx context.Context, httpc *http.Client, logger *slog.Logger, env exeenv.Environment) LLMIntegrationDiscoveryResult {
	if httpc == nil {
		httpc = http.DefaultClient
	}

	var ints reflectionIntegrationsResponse
	if ok, reflectionStatus := fetchJSONStatus(ctx, httpc, env.ReflectionURL()+"/integrations", &ints); !ok {
		logger.Warn("LLM integration discovery: reflection fetch failed; trying default integration")
		integ, catalogFound, llmStatus := loadLLMIntegration(ctx, httpc, logger, env, reflectionIntegration{Name: "llm"})
		missing := func(status int) bool { return status == http.StatusForbidden || status == http.StatusNotFound }
		completeAbsence := missing(reflectionStatus) && missing(llmStatus)
		result := LLMIntegrationDiscoveryResult{Found: catalogFound, Incomplete: !completeAbsence, ReflectionFailed: !completeAbsence}
		if llmStatus == http.StatusUnauthorized || missing(llmStatus) {
			result.DeniedURLs = append(result.DeniedURLs, env.IntegrationURL("llm", false))
		}
		if integ != nil {
			integ.Primary = true
			result.Integrations = append(result.Integrations, integ)
		}
		return result
	}

	var llmIntegrations []reflectionIntegration
	for _, i := range ints.Integrations {
		if i.Type == "llm" && i.Name != "" {
			llmIntegrations = append(llmIntegrations, i)
		}
	}
	if len(llmIntegrations) == 0 {
		return LLMIntegrationDiscoveryResult{}
	}
	// llm leads whatever else is attached; the first attached is primary even
	// when its catalog fails, so its IDs never pass to another account.
	sortName := func(i reflectionIntegration) string {
		if i.Name == "llm" {
			return ""
		}
		return i.Name
	}
	slices.SortFunc(llmIntegrations, func(a, b reflectionIntegration) int {
		return cmp.Or(cmp.Compare(sortName(a), sortName(b)), cmp.Compare(a.host(env), b.host(env)))
	})

	result := LLMIntegrationDiscoveryResult{Found: true}
	for i, integ := range llmIntegrations {
		config, verified, status := loadLLMIntegration(ctx, httpc, logger, env, integ)
		denied := status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
		if denied {
			result.Incomplete = true
		}
		if !verified && !denied {
			result.Incomplete = true
			result.Unverified = append(result.Unverified, &LLMIntegrationConfig{
				Name: integ.Name, Host: integ.host(env), URL: env.IntegrationURL(integ.Name, integ.Team), Primary: i == 0,
			})
		}
		if config != nil {
			config.Primary = i == 0
			result.Integrations = append(result.Integrations, config)
		}
	}
	return result
}

func loadLLMIntegration(ctx context.Context, httpc *http.Client, logger *slog.Logger, env exeenv.Environment, integ reflectionIntegration) (*LLMIntegrationConfig, bool, int) {
	host := integ.host(env)
	base := env.IntegrationURL(integ.Name, integ.Team)
	var catalog llmIntegrationModelCatalog
	ok, status := fetchJSONStatus(ctx, httpc, base+"/models.json", &catalog)
	if !ok {
		logger.Warn("LLM integration discovery: models.json fetch failed; skipping", "name", integ.Name, "host", host)
		return nil, false, status
	}

	models := integrationModelsFromCatalog(catalog)
	transcriptionModels := transcriptionModelsFromCatalog(catalog)
	if len(models) == 0 && len(transcriptionModels) == 0 {
		logger.Warn("LLM integration discovery: models.json returned no supported models; skipping", "name", integ.Name, "host", host)
		return nil, true, http.StatusOK
	}
	webSearchEndpoint := resolveIntegrationWebSearch(base, catalog.WebSearch)
	logger.Info("Discovered exe.dev LLM integration", "name", integ.Name, "host", host, "models", len(models), "transcription_models", len(transcriptionModels))
	return &LLMIntegrationConfig{
		Name:                integ.Name,
		Host:                host,
		URL:                 base,
		Models:              models,
		TranscriptionModels: transcriptionModels,
		PreferredModel:      catalog.PreferredModel,
		PreferredReasoning:  catalog.PreferredReasoning,
		WebSearchEndpoint:   webSearchEndpoint,
	}, true, http.StatusOK
}

func resolveIntegrationWebSearch(base string, ws *integrationWebSearch) string {
	if ws == nil {
		return ""
	}
	ep := strings.TrimSpace(ws.Endpoint)
	if ep == "" {
		return ""
	}
	baseURL, err := url.Parse(base)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return ""
	}
	ref, err := url.Parse(ep)
	if err != nil {
		return ""
	}
	resolved := baseURL.ResolveReference(ref)
	if (resolved.Scheme != "http" && resolved.Scheme != "https") || resolved.Host == "" {
		return ""
	}
	// Restrict discovered web_search endpoints to the integration's own origin
	// so an untrusted catalog cannot redirect searches to arbitrary hosts.
	if !strings.EqualFold(resolved.Scheme, baseURL.Scheme) || !strings.EqualFold(resolved.Host, baseURL.Host) {
		return ""
	}
	return resolved.String()
}

func integrationModelsFromCatalog(catalog llmIntegrationModelCatalog) []IntegrationModel {
	if catalog.SchemaVersion != 1 {
		return nil
	}
	var out []IntegrationModel
	for _, model := range catalog.Models {
		if model.ID == "" || model.apiModelName() == "" || !integrationModelSupportedByShelley(model) {
			continue
		}
		out = append(out, model)
	}
	return out
}

func transcriptionModelsFromCatalog(catalog llmIntegrationModelCatalog) []IntegrationModel {
	if catalog.SchemaVersion != 1 {
		return nil
	}
	var out []IntegrationModel
	for _, model := range catalog.Models {
		if model.ID != "" && model.apiModelName() != "" && (slices.Contains(model.APIs, "openai_transcriptions") || slices.Contains(model.APIs, "deepgram_listen")) {
			out = append(out, model)
		}
	}
	return out
}

func integrationModelSupportedByShelley(model IntegrationModel) bool {
	_, ok := integrationAPIType(model)
	return ok
}

// fetchJSON GETs url with a per-call timeout and decodes JSON into out.
// Returns false on any error (network, status, decode).
func fetchJSON(ctx context.Context, httpc *http.Client, url string, out any) bool {
	ok, _ := fetchJSONStatus(ctx, httpc, url, out)
	return ok
}

func fetchJSONStatus(ctx context.Context, httpc *http.Client, url string, out any) (bool, int) {
	ctx, cancel := context.WithTimeout(ctx, integrationDiscoveryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return false, 0
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return false, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, resp.StatusCode
	}
	return json.NewDecoder(resp.Body).Decode(out) == nil, resp.StatusCode
}

// CatalogHasServeableModels reports whether an "llm" integration models.json
// body would yield at least one model Shelley can actually serve.
//
// Exported for the server's no-models diagnosis, which probes this endpoint to
// tell "the llm integration is missing" apart from "it is reachable and
// serving". That question is only meaningful in discovery's own terms: a
// catalog can be valid JSON yet contain nothing usable (unsupported api types,
// missing ids), in which case discovery produces no models. Sharing this
// helper keeps the diagnosis from drifting away from what discovery does.
func CatalogHasServeableModels(body []byte) bool {
	var catalog llmIntegrationModelCatalog
	if err := json.Unmarshal(body, &catalog); err != nil {
		return false
	}
	return len(integrationModelsFromCatalog(catalog)) > 0
}
