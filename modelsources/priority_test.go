package modelsources

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"shelley.exe.dev/llm"
	"shelley.exe.dev/models"
)

func TestIntegrationPriority(t *testing.T) {
	const gateway = "https://llm.int.exe.xyz"
	for _, tc := range []struct {
		name, base, provider, model, mode, api, field, value string
	}{
		{"ChatGPT Sol", gateway, "openai", "gpt-6.2-sol", "chatgpt", "openai_responses", "service_tier", "priority"},
		{"managed Sol", gateway, "openai", "gpt-6.2-sol", "managed", "openai_responses", "service_tier", "fast"},
		{"managed 5.6 Sol", gateway, "openai", "gpt-5.6-sol", "managed", "openai_responses", "service_tier", "fast"},
		{"managed Opus", gateway, "anthropic", "claude-opus-5-5", "managed", "anthropic_messages", "speed", "fast"},
		{"ChatGPT 5.6 Sol", gateway, "openai", "gpt-5.6-sol", "chatgpt", "openai_responses", "", ""},
		{"ChatGPT Astra", gateway, "openai", "gpt-6.2-astra", "chatgpt", "openai_responses", "", ""},
		{"byok Sol", gateway, "openai", "gpt-6.2-sol", "byok", "openai_responses", "", ""},
		{"Opus without billing mode", gateway, "anthropic", "claude-opus-5-5", "", "anthropic_messages", "", ""},
		{"OpenAI Chat API", gateway, "openai", "gpt-6.2-sol", "chatgpt", "openai_chat", "", ""},
		{"different provider", gateway, "xai", "gpt-6.2-sol", "managed", "openai_responses", "", ""},
		{"different Anthropic provider", gateway, "custom", "claude-opus-5-5", "managed", "anthropic_messages", "", ""},
		{"untrusted Sol endpoint", gateway + ".example.test", "openai", "gpt-6.2-sol", "chatgpt", "openai_responses", "", ""},
		{"unverified Opus endpoint path", gateway + "/custom", "anthropic", "claude-opus-5-5", "managed", "anthropic_messages", "", ""},
		{"direct OpenAI", "https://api.openai.com", "openai", "gpt-6.2-sol", "managed", "openai_responses", "", ""},
		{"direct Anthropic", "https://api.anthropic.com", "anthropic", "claude-opus-5-5", "managed", "anthropic_messages", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reqBody map[string]json.RawMessage
			api := map[string]models.APIType{
				"openai_responses":   models.APITypeOpenAIResponses,
				"openai_chat":        models.APITypeOpenAIChat,
				"anthropic_messages": models.APITypeAnthropicMessages,
			}[tc.api]
			httpc := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				reqBody = nil
				if err := json.NewDecoder(req.Body).Decode(&reqBody); err != nil {
					t.Fatal(err)
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(integrationResponse(t, api))),
				}, nil
			})}
			integration := &LLMIntegrationConfig{
				Name: "llm",
				URL:  tc.base,
				Models: []IntegrationModel{{
					ID: tc.provider + "/" + tc.model, NativeID: tc.model,
					Provider: tc.provider, APIs: []string{tc.api}, ExeDev: IntegrationModelExeDev{Mode: tc.mode},
				}},
			}
			built := Build(models.All(), []Source{LLMIntegration(integration, "")}, httpc, nil)
			if len(built) != 1 {
				t.Fatalf("expected one route, got %v", built)
			}
			mgr, err := models.NewManager(&models.Config{Models: built})
			if err != nil {
				t.Fatal(err)
			}
			svc, err := mgr.GetService(built[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := llm.SupportsPriority(svc), tc.field != ""; got != want {
				t.Fatalf("SupportsPriority = %v, want %v", got, want)
			}
			for _, priority := range []bool{false, true} {
				_, err := svc.Do(t.Context(), &llm.Request{
					Priority: priority,
					Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hello"}}}},
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, field := range []string{"service_tier", "speed"} {
					var want string
					if priority && tc.field == field {
						want = `"` + tc.value + `"`
					}
					if got := string(reqBody[field]); got != want {
						t.Errorf("Priority=%v: %s = %q, want %q", priority, field, got, want)
					}
				}
			}
		})
	}
}
