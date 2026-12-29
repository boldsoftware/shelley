package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/predictable"
	"shelley.exe.dev/models"
	"shelley.exe.dev/modelsources"
	"shelley.exe.dev/subpub"
)

type modelListReasoningService struct{ llm.Service }

func (s *modelListReasoningService) SupportsReasoning() bool { return true }
func (s *modelListReasoningService) SupportedReasoningLevels() []llm.ThinkingLevel {
	return []llm.ThinkingLevel{llm.ThinkingLevelOff, llm.ThinkingLevelHigh, llm.ThinkingLevelMax}
}

func TestHandleModelsCarriesIntegrationMode(t *testing.T) {
	var catalog struct {
		Models []modelsources.IntegrationModel `json:"models"`
	}
	if err := json.Unmarshal([]byte(`{
		"models": [
			{"id":"openai/subscription","native_id":"gpt-5.6-luna","provider":"openai","apis":["openai_chat"],"exe_dev":{"mode":"chatgpt"}},
			{"id":"openai/managed","provider":"openai","apis":["openai_chat"],"exe_dev":{"mode":"managed"}},
			{"id":"openai/byok","provider":"openai","apis":["openai_chat"],"exe_dev":{"mode":"byok"}},
			{"id":"openai/future-mode","provider":"openai","apis":["openai_chat"],"exe_dev":{"mode":"future"}},
			{"id":"openai/chatgpt-name-only","provider":"openai","apis":["openai_chat"]}
		]
	}`), &catalog); err != nil {
		t.Fatal(err)
	}
	integration := &modelsources.LLMIntegrationConfig{
		Name:   "llm",
		Host:   "llm.int.exe.xyz",
		URL:    "https://llm.int.exe.xyz",
		Models: catalog.Models,
	}
	requests := 0
	httpc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		return nil, errors.New("unexpected LLM request to " + req.URL.String())
	})}
	built := modelsources.Build(nil, []modelsources.Source{modelsources.LLMIntegration(integration, "")}, httpc, nil)
	mgr, err := models.NewManager(&models.Config{Models: built})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	if info := mgr.GetModelInfo("subscription"); info == nil || info.Mode != "chatgpt" {
		t.Fatalf("manager subscription info = %+v, want mode chatgpt", info)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
	rec := httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	if requests != 0 {
		t.Fatalf("made %d unexpected LLM requests", requests)
	}

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	var response []map[string]json.RawMessage
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]json.RawMessage{}
	for _, model := range response {
		var id string
		if err := json.Unmarshal(model["id"], &id); err != nil {
			t.Fatal(err)
		}
		got[id] = model
	}
	if len(got) != 5 {
		t.Fatalf("models = %v, want five catalog models", got)
	}
	if name := string(got["subscription"]["api_model_name"]); name != `"gpt-5.6-luna"` {
		t.Errorf("subscription API model name = %s, want native name gpt-5.6-luna", name)
	}
	if base := string(got["subscription"]["base_url"]); base != `"https://llm.int.exe.xyz"` {
		t.Errorf("subscription base URL = %s, want integration URL", base)
	}
	for id, want := range map[string]string{
		"subscription": "chatgpt",
		"managed":      "managed",
		"byok":         "byok",
		"future-mode":  "future",
	} {
		model, ok := got[id]
		if !ok {
			t.Fatalf("model %q missing from response", id)
		}
		var mode string
		if err := json.Unmarshal(model["mode"], &mode); err != nil {
			t.Errorf("%s mode: %v", id, err)
		} else if mode != want {
			t.Errorf("%s mode = %q, want %q", id, mode, want)
		}
	}
	model, ok := got["chatgpt-name-only"]
	if !ok {
		t.Fatal("model \"chatgpt-name-only\" missing from response")
	}
	if mode, ok := model["mode"]; ok {
		t.Errorf("chatgpt-name-only response = %s, want mode omitted", mode)
	}
}

func TestHandleModelsIncludesReasoningLevels(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{Models: []models.Built{{
		ID:       "reasoning-model",
		Provider: models.ProviderBuiltIn,
		Service:  &modelListReasoningService{Service: predictable.NewService()},
	}}})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
	rec := httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))

	var got []ModelInfo
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].SupportsReasoning {
		t.Fatalf("models = %+v", got)
	}
	want := []string{"off", "high", "max"}
	if len(got[0].ReasoningLevels) != len(want) {
		t.Fatalf("reasoning_levels = %v, want %v", got[0].ReasoningLevels, want)
	}
	for i := range want {
		if got[0].ReasoningLevels[i] != want[i] {
			t.Fatalf("reasoning_levels = %v, want %v", got[0].ReasoningLevels, want)
		}
	}
}

func TestHandleModelsReportsMaxContextTokens(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{Models: []models.Built{
		{ID: "sol", Provider: models.ProviderOpenAI, APIModelName: "gpt-5.6-sol", BaseURL: "https://api.openai.com", Service: predictable.NewService()},
		{ID: "opus", Provider: models.ProviderAnthropic, APIModelName: "claude-opus-5", BaseURL: "https://llm.int.exe.xyz", Service: predictable.NewService()},
		{ID: "crawdesk-ds", Provider: models.Provider("crawdesk"), APIModelName: "DeepSeek-V4.1-Flash-1214-MLX-Serve-Lossless", BaseURL: "https://crawdesk-llm.int.exe.xyz", ContextWindow: 1048576, Service: predictable.NewService()},
		{ID: "mystery", Provider: models.ProviderBuiltIn, APIModelName: "not-in-models-dev", Service: predictable.NewService()},
	}})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
	rec := httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))

	var got []ModelInfo
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"sol": 272000, "opus": 1000000, "crawdesk-ds": 1048576, "mystery": 0}
	for _, m := range got {
		if m.MaxContextTokens != want[m.ID] {
			t.Errorf("%s max_context_tokens = %d, want %d", m.ID, m.MaxContextTokens, want[m.ID])
		}
	}
}

func TestHandleModelRefreshReturnsRefreshedModels(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{
		Models: []models.Built{
			{
				ID:       "old-built",
				Provider: models.ProviderBuiltIn,
				Source:   "old source",
				Service:  predictable.NewService(),
			},
		},
		Logger: slog.Default(),
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	s := &Server{
		db:         testDB(t),
		llmManager: mgr,
		logger:     slog.Default(),
		streamPub:  subpub.New[StreamResponse](),
		refreshBuiltModels: func(context.Context) ([]models.Built, error) {
			return []models.Built{
				{
					ID:       "new-built",
					Provider: models.ProviderBuiltIn,
					Source:   "new source",
					Service:  predictable.NewService(),
				},
				{
					ID:       models.Default().ID,
					Provider: models.ProviderAnthropic,
					Source:   "new source",
					Service:  predictable.NewService(),
				},
			}, nil
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	next := s.streamPub.Subscribe(ctx, -1)
	req := httptest.NewRequest(http.MethodPost, "/api/models/refresh", nil)
	rec := httptest.NewRecorder()
	s.handleModelRefresh(rec, req)
	cancel()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	var got []ModelInfo
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got) != 2 || got[0].ID != "new-built" || got[0].Source != "new source" {
		t.Fatalf("models = %+v, want new-built first", got)
	}
	if got[0].IsDefault || !got[1].IsDefault {
		t.Fatalf("models = %+v, want the ready tier-1 refreshed model marked default", got)
	}
	if mgr.HasModel("old-built") {
		t.Fatal("old built model was not removed")
	}
	if event, ok := next(); !ok || !event.ModelsChanged {
		t.Fatalf("catalog event = %+v, ok=%v", event, ok)
	}
	if event, ok := next(); ok {
		t.Fatalf("unexpected extra event: %+v", event)
	}
}

func TestModelDiscoveryPublication(t *testing.T) {
	built := func(id string) []models.Built {
		return []models.Built{{ID: id, Provider: models.ProviderBuiltIn, Service: predictable.NewService()}}
	}
	mgr, err := models.NewManager(&models.Config{Models: built("old-built")})
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(testDB(t), mgr, claudetool.ToolSetConfig{}, slog.Default(), false, "", "")
	s.hooksDir = t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	s.SetModelCatalogRefresher(func(context.Context) ([]models.Built, bool, error) {
		close(started)
		<-release
		return built("new-built"), true, nil
	}, false)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.handleModelRefresh(rec, httptest.NewRequest(http.MethodPost, "/api/models/refresh", nil))
		done <- rec
	}()
	<-started
	read := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
		read <- rec
	}()
	select {
	case rec := <-read:
		if rec.Header().Get("X-Shelley-Model-Discovery-Incomplete") != "" || !strings.Contains(rec.Body.String(), "old-built") {
			t.Fatalf("during discovery: header=%v body=%s", rec.Header(), rec.Body.String())
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("GET blocked on discovery")
	}
	init := indexInitData(t, s)
	if init["model_discovery_incomplete"] != false || !strings.Contains(fmt.Sprint(init["models"]), "old-built") {
		t.Fatalf("bootstrap during discovery = %+v", init)
	}
	close(release)
	rec := <-done
	if rec.Code != http.StatusOK || rec.Header().Get("X-Shelley-Model-Discovery-Incomplete") != "true" || !strings.Contains(rec.Body.String(), "new-built") {
		t.Fatalf("refresh: status=%d header=%v body=%s", rec.Code, rec.Header(), rec.Body.String())
	}
	rec = httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	if rec.Header().Get("X-Shelley-Model-Discovery-Incomplete") != "true" || !strings.Contains(rec.Body.String(), "new-built") {
		t.Fatalf("GET after refresh: header=%v body=%s", rec.Header(), rec.Body.String())
	}
	init = indexInitData(t, s)
	if init["model_discovery_incomplete"] != true || !strings.Contains(fmt.Sprint(init["models"]), "new-built") {
		t.Fatalf("bootstrap after refresh = %+v", init)
	}
}

func TestModelRefreshCanceledDoesNotPublish(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{Models: []models.Built{{ID: "old-built", Provider: models.ProviderBuiltIn, Service: predictable.NewService()}}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
	ctx, cancel := context.WithCancel(t.Context())
	s.SetModelCatalogRefresher(func(context.Context) ([]models.Built, bool, error) {
		cancel()
		return []models.Built{{ID: "new-built", Provider: models.ProviderBuiltIn, Service: predictable.NewService()}}, true, nil
	}, false)
	rec := httptest.NewRecorder()
	s.handleModelRefresh(rec, httptest.NewRequest(http.MethodPost, "/api/models/refresh", nil).WithContext(ctx))
	if rec.Code != http.StatusRequestTimeout || !mgr.HasModel("old-built") || mgr.HasModel("new-built") {
		t.Fatalf("refresh status=%d old=%v new=%v", rec.Code, mgr.HasModel("old-built"), mgr.HasModel("new-built"))
	}
	_, incomplete := s.modelSnapshot()
	if incomplete {
		t.Fatal("canceled refresh published incomplete status")
	}
}

func TestHandleModelsAssignsTiers(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{
		Models: []models.Built{
			{ID: "claude-opus-4.8", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "claude-opus-4.7", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "gpt-6-astra", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
			{ID: "gpt-6-sol", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
			{ID: "gpt-6-luna", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
			{ID: "gpt-5.6-sol", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
			{ID: "gpt-5.6-luna", Provider: models.ProviderOpenAI, Service: predictable.NewService()},
		},
		Logger: slog.Default(),
	})
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}

	req := httptest.NewRequest(http.MethodGet, "/api/models", nil)
	rec := httptest.NewRecorder()
	s.handleModels(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	var got []ModelInfo
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	tiers := map[string]int{}
	for _, m := range got {
		tiers[m.ID] = m.Tier
	}
	if tiers["claude-opus-4.8"] != models.Tier1 {
		t.Errorf("opus-4.8 tier = %d, want %d", tiers["claude-opus-4.8"], models.Tier1)
	}
	if tiers["claude-opus-4.7"] != models.Tier2 {
		t.Errorf("opus-4.7 tier = %d, want %d", tiers["claude-opus-4.7"], models.Tier2)
	}
	for _, id := range []string{"gpt-6-astra", "gpt-6-sol", "gpt-6-luna"} {
		if tiers[id] != models.Tier1 {
			t.Errorf("%s tier = %d, want %d", id, tiers[id], models.Tier1)
		}
	}
	if tiers["gpt-5.6-sol"] != models.Tier2 {
		t.Errorf("gpt-5.6-sol tier = %d, want %d", tiers["gpt-5.6-sol"], models.Tier2)
	}
	if tiers["gpt-5.6-luna"] != models.Tier1 {
		t.Errorf("gpt-5.6-luna tier = %d, want %d while subscription access lags", tiers["gpt-5.6-luna"], models.Tier1)
	}
}

// The exe.dev LLM integration advertises Gemini 4 alongside Gemini 3.x; the
// picker should lead with Gemini 4 and point 3.x chats at its successor.
func TestHandleModelsHighlightsGemini4(t *testing.T) {
	var advertised []modelsources.IntegrationModel
	for _, native := range []string{"gemini-4-neon", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-4-argon", "gemini-3.8-flash", "gemini-3.1-pro-preview"} {
		advertised = append(advertised, modelsources.IntegrationModel{
			ID: "google/" + native, Provider: "google", NativeID: native, APIs: []string{"gemini_generate_content"},
		})
	}
	built := modelsources.Build(models.All(), []modelsources.Source{modelsources.LLMIntegration(&modelsources.LLMIntegrationConfig{
		Name: "llm", Host: "llm.int.exe.xyz", URL: "https://llm.int.exe.xyz", Models: advertised,
	}, "")}, &http.Client{}, nil)
	mgr, err := models.NewManager(&models.Config{Models: built, Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}

	rec := httptest.NewRecorder()
	s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	var got []ModelInfo
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	listed := map[string]ModelInfo{}
	for _, m := range got {
		listed[m.ID] = m
	}
	for id, want := range map[string]struct {
		tier    int
		upgrade string
	}{
		"gemini-4-neon":     {tier: models.Tier1},
		"gemini-4-hydrogen": {tier: models.Tier1},
		"gemini-4-carbon":   {tier: models.Tier1},
		"gemini-4-argon":    {tier: models.Tier2},
		"gemini-3.8-flash":  {tier: models.Tier2, upgrade: "gemini-4-hydrogen"},
		"gemini-3.1-pro":    {tier: models.Tier2, upgrade: "gemini-4-neon"},
	} {
		m, ok := listed[id]
		if !ok {
			t.Errorf("%s missing from %+v", id, got)
			continue
		}
		var upgrade string
		if m.Upgrade != nil {
			upgrade = m.Upgrade.To
			if m.Upgrade.Kind != string(models.UpgradeGeneration) || m.Upgrade.Line != "Gemini" {
				t.Errorf("%s upgrade = %+v", id, m.Upgrade)
			}
		}
		if m.Tier != want.tier || upgrade != want.upgrade {
			t.Errorf("%s tier = %d upgrade = %q, want %d %q", id, m.Tier, upgrade, want.tier, want.upgrade)
		}
	}
}

// Helium succeeds Hydrogen (and 3.8 Flash before it): it leads the picker
// beside Neon and Carbon, takes over background work, and Neon stays the
// default for a Gemini-only setup.
func TestHandleModelsLeadsWithGeminiHelium(t *testing.T) {
	var advertised []modelsources.IntegrationModel
	for _, native := range []string{"gemini-4-neon", "gemini-helium", "gemini-4-hydrogen", "gemini-4-carbon", "gemini-3.8-flash", "gemini-3.1-pro-preview"} {
		advertised = append(advertised, modelsources.IntegrationModel{
			ID: "google/" + native, Provider: "google", NativeID: native, APIs: []string{"gemini_generate_content"},
		})
	}
	for name, source := range map[string]modelsources.Source{
		"exe.dev integration": modelsources.LLMIntegration(&modelsources.LLMIntegrationConfig{
			Name: "llm", Host: "llm.int.exe.xyz", URL: "https://llm.int.exe.xyz", Models: advertised,
		}, ""),
		"GEMINI_API_KEY": modelsources.Env("", "", "test-key", ""),
	} {
		t.Run(name, func(t *testing.T) {
			built := modelsources.Build(models.All(), []modelsources.Source{source}, &http.Client{}, nil)
			mgr, err := models.NewManager(&models.Config{Models: built, Logger: slog.Default()})
			if err != nil {
				t.Fatal(err)
			}
			if got := mgr.GetWorkhorseModelID("gemini-4-neon"); got != "gemini-helium" {
				t.Errorf("workhorse = %q, want gemini-helium", got)
			}
			s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
			rec := httptest.NewRecorder()
			s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
			}
			var got []ModelInfo
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			listed := map[string]ModelInfo{}
			for _, m := range got {
				listed[m.ID] = m
				if m.IsDefault && m.ID != "gemini-4-neon" {
					t.Errorf("default = %s, want gemini-4-neon", m.ID)
				}
			}
			for id, want := range map[string]struct {
				tier    int
				upgrade string
			}{
				"gemini-4-neon":     {tier: models.Tier1},
				"gemini-helium":     {tier: models.Tier1},
				"gemini-4-carbon":   {tier: models.Tier1},
				"gemini-4-hydrogen": {tier: models.Tier2, upgrade: "gemini-helium"},
				"gemini-3.8-flash":  {tier: models.Tier2, upgrade: "gemini-helium"},
				"gemini-3.1-pro":    {tier: models.Tier2, upgrade: "gemini-4-neon"},
			} {
				m, ok := listed[id]
				if !ok {
					t.Errorf("%s missing from %+v", id, got)
					continue
				}
				var upgrade string
				if m.Upgrade != nil {
					upgrade = m.Upgrade.To
				}
				if m.Tier != want.tier || upgrade != want.upgrade {
					t.Errorf("%s tier = %d upgrade = %q, want %d %q", id, m.Tier, upgrade, want.tier, want.upgrade)
				}
			}
			if !listed["gemini-4-neon"].IsDefault {
				t.Error("gemini-4-neon is not the default")
			}
		})
	}
}

func TestAssignModelTiersKeepsCustomModelsProminent(t *testing.T) {
	modelList := []ModelInfo{
		{ID: "gpt-5.6-sol", Source: "llm.int.exe.xyz", Ready: true},
		{ID: "upstream-only", Source: "llm.int.exe.xyz", Ready: true},
		{ID: "my-custom-model", Source: models.SourceCustomLabel, Ready: true},
	}

	assignModelTiers(modelList)

	want := map[string]int{
		"gpt-5.6-sol":     models.Tier1,
		"upstream-only":   models.Tier2,
		"my-custom-model": models.Tier1,
	}
	for _, model := range modelList {
		if model.Tier != want[model.ID] {
			t.Errorf("%s tier = %d, want %d", model.ID, model.Tier, want[model.ID])
		}
	}
}

func testDB(t *testing.T) *db.DB {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	return database
}

func TestModelUpgradeDismissedPerPair(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{
		Models: []models.Built{
			{ID: "claude-opus-4.7", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "claude-opus-4.8", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "claude-opus-5.5", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
		},
		Logger: slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{db: testDB(t), llmManager: mgr, logger: slog.Default()}
	if err := s.db.SetSetting(context.Background(), upgradeDismissedKeyPrefix+"claude-opus-5.5", "1"); err != nil {
		t.Fatal(err)
	}
	upgrades := func() map[string]string {
		rec := httptest.NewRecorder()
		s.handleModels(rec, httptest.NewRequest(http.MethodGet, "/api/models", nil))
		var got []ModelInfo
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, m := range got {
			if m.Upgrade != nil {
				out[m.ID] = m.Upgrade.To
			}
		}
		return out
	}
	if got := upgrades(); got["claude-opus-4.7"] != "claude-opus-5.5" || got["claude-opus-4.8"] != "claude-opus-5.5" {
		t.Fatalf("before dismiss: %v", got)
	}
	rec := httptest.NewRecorder()
	s.handleDismissModelUpgrade(rec, httptest.NewRequest(http.MethodPost, "/api/model-upgrade/dismiss", strings.NewReader(`{"from":"claude-opus-4.7","to":"claude-opus-5.5"}`)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss status = %d", rec.Code)
	}
	if got := upgrades(); got["claude-opus-4.7"] != "" || got["claude-opus-4.8"] != "claude-opus-5.5" {
		t.Fatalf("after dismiss: %v", got)
	}
	rec = httptest.NewRecorder()
	s.handleDismissModelUpgrade(rec, httptest.NewRequest(http.MethodPost, "/api/model-upgrade/dismiss", strings.NewReader(`{"from":"claude-opus-4.7","to":"nope"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown target status = %d", rec.Code)
	}
}

func TestUpgradePromptPerDestination(t *testing.T) {
	s := &Server{db: testDB(t)}
	ctx := context.Background()
	if err := s.db.SetSetting(ctx, "model_upgrade_prompt_done", "1"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.handleDismissUpgradePrompt(rec, httptest.NewRequest(http.MethodPost, "/api/model-upgrade/prompt-dismissed", strings.NewReader(`{"to":"claude-opus-4.8"}`)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss: %d %s", rec.Code, rec.Body)
	}
	list := []ModelInfo{{ID: "claude-opus-4.8"}, {ID: "claude-opus-5.5"}}
	if err := s.hideDismissedUpgrades(ctx, list); err != nil {
		t.Fatal(err)
	}
	if !list[0].UpgradePromptDone || list[1].UpgradePromptDone {
		t.Fatalf("only the answered destination should be marked: %+v", list)
	}
}

func TestUpgradeAllMovesOtherConversations(t *testing.T) {
	mgr, err := models.NewManager(&models.Config{
		Models: []models.Built{
			{ID: "claude-opus-4.7", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "claude-opus-5.5", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
			{ID: "claude-opus-4.8", Provider: models.ProviderAnthropic, Service: predictable.NewService()},
		},
		Logger: slog.Default(),
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := newTestServer(t)
	s.llmManager = mgr
	s.predictableOnly = false
	ctx := context.Background()
	old := "claude-opus-4.7"
	newest := "claude-opus-5.5"
	slug := "behind"
	behind, err := s.db.CreateConversation(ctx, &slug, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	slug2 := "atop"
	atop, err := s.db.CreateConversation(ctx, &slug2, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	slug3 := "elsewhere"
	other, err := s.db.CreateConversation(ctx, &slug3, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// "elsewhere" has the same upgrade but a different model, so it stays.
	for id, model := range map[string]string{behind.ConversationID: old, atop.ConversationID: newest, other.ConversationID: "claude-opus-4.8"} {
		rec := httptest.NewRecorder()
		s.handleConversationSettings(rec, httptest.NewRequest(http.MethodPost, "/api/conversation/"+id+"/settings", strings.NewReader(`{"model":"`+model+`"}`)), id)
		if rec.Code != http.StatusOK {
			t.Fatalf("seed %s = %d, body %q", id, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	s.handleUpgradeAllModels(rec, httptest.NewRequest(http.MethodPost, "/api/model-upgrade/apply-all", strings.NewReader(`{"from":"claude-opus-4.7","to":"claude-opus-4.8"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a target that is not the offered upgrade = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	s.handleUpgradeAllModels(rec, httptest.NewRequest(http.MethodPost, "/api/model-upgrade/apply-all", strings.NewReader(`{"from":"claude-opus-4.7","to":"claude-opus-5.5"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != "{\"skipped\":0,\"upgraded\":1}\n" {
		t.Fatalf("body = %q", got)
	}
	moved, err := s.db.GetConversationByID(ctx, behind.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if derefString(moved.Model) != newest {
		t.Fatalf("behind model = %q", derefString(moved.Model))
	}
	untouched, err := s.db.GetConversationByID(ctx, other.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if derefString(untouched.Model) != "claude-opus-4.8" {
		t.Fatalf("other model = %q", derefString(untouched.Model))
	}
	if done, err := s.db.GetSetting(ctx, upgradePromptKey("claude-opus-5.5")); err != nil || done == "" {
		t.Fatalf("prompt key = %q, %v", done, err)
	}
}

// A conversation saved its model under an ID the model has since lost (it
// was "@llm" while another integration was primary). Sends still reach that
// model, and the model list names the old ID so the UI can follow it.
func TestConversationFindsItsModelByFormerID(t *testing.T) {
	t.Parallel()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	ps := predictable.NewService()
	mgr, err := models.NewManager(&models.Config{Models: []models.Built{
		{ID: "gpt-5.5", Provider: models.ProviderOpenAI, Source: "llm.int.exe.xyz", Service: ps},
		{
			ID: "claude-opus-4.7", Aliases: []string{"claude-opus-4.7@llm"},
			Provider: models.ProviderAnthropic, Source: "llm.int.exe.xyz", Service: ps,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(database, mgr, claudetool.ToolSetConfig{}, slog.New(slog.DiscardHandler), false, "claude-opus-4.7@llm", "")
	srv.hooksDir = t.TempDir()
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)
	ts := httptest.NewServer(srv.tcpHandler(mux))
	t.Cleanup(ts.Close)
	e := &profileEnv{t: t, database: database, ps: ps, ts: ts, srv: srv}

	var listed []ModelInfo
	if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/models", "")), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 || strings.Join(listed[1].Aliases, ",") != "claude-opus-4.7@llm" {
		t.Fatalf("models = %+v, want claude-opus-4.7 with its former ID", listed)
	}
	if got := srv.effectiveDefaultModel(listed); got != "claude-opus-4.7" {
		t.Errorf("default model = %q, want the one configured by its former ID", got)
	}

	cwd, model := t.TempDir(), "claude-opus-4.7@llm"
	conv, err := database.CreateConversation(t.Context(), nil, true, &cwd, &model, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	e.want(202, "POST", "/api/conversation/"+conv.ConversationID+"/chat", `{"message":"hello"}`)
	waitFor(t, 10*time.Second, func() bool {
		return slices.ContainsFunc(listMessages(t, database, conv.ConversationID), func(m generated.Message) bool {
			return m.Type == string(db.MessageTypeAgent) && m.LlmData != nil && strings.Contains(*m.LlmData, `"EndOfTurn":true`)
		})
	})

	// A saved setting (here a switch back, as a profile would make) may name
	// it by its former ID too.
	e.want(200, "POST", "/api/conversation/"+conv.ConversationID+"/settings", `{"model":"gpt-5.5"}`)
	e.want(200, "POST", "/api/conversation/"+conv.ConversationID+"/settings", `{"model":"claude-opus-4.7@llm"}`)

	// A chat started from a profile saved under the former ID, with the
	// current one as the UI sends it, hasn't edited the profile's settings,
	// so it keeps following them.
	e.want(201, "POST", "/api/profiles", `{"name":"Old","model":"claude-opus-4.7@llm"}`)
	var created struct {
		ConversationID string `json:"conversation_id"`
	}
	body := e.want(201, "POST", "/api/conversations/new", `{"message":"hello","cwd":"`+cwd+`","model":"claude-opus-4.7","conversation_options":{"profile":"Old"}}`)
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool {
		return slices.ContainsFunc(listMessages(t, database, created.ConversationID), func(m generated.Message) bool {
			return m.Type == string(db.MessageTypeAgent)
		})
	})
	fromProfile, err := database.GetConversationByID(t.Context(), created.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if opts := db.ParseConversationOptions(fromProfile.ConversationOptions); opts.Profile != "Old" || opts.SettingsEdited {
		t.Errorf("conversation from profile: %+v, want profile Old unedited", opts)
	}

	// One saved under the former ID with the profile's settings, as before
	// the rename, keeps following it.
	old, err := srv.getProfile(t.Context(), "Old")
	if err != nil {
		t.Fatal(err)
	}
	var opts db.ConversationOptions
	ConversationSettings{Profile: old.Name, Settings: old.Settings}.applyTo(&opts)
	following, err := database.CreateConversation(t.Context(), nil, true, &cwd, &model, opts)
	if err != nil {
		t.Fatal(err)
	}
	e.want(202, "POST", "/api/conversation/"+following.ConversationID+"/chat", `{"message":"hello"}`)
	waitFor(t, 10*time.Second, func() bool {
		return slices.ContainsFunc(listMessages(t, database, following.ConversationID), func(m generated.Message) bool {
			return m.Type == string(db.MessageTypeAgent) || m.Type == string(db.MessageTypeError)
		})
	})
	for _, m := range listMessages(t, database, following.ConversationID) {
		if m.Type == string(db.MessageTypeError) {
			t.Errorf("following conversation: %s", *m.LlmData)
		}
	}
}
