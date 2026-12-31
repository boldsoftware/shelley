package modelsources

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"shelley.exe.dev/models"
)

type webSearchEndpointChecker interface {
	WebSearchEndpoint() string
}

func TestDiscoverLLMIntegrationsWebSearchConfig(t *testing.T) {
	cases := []struct {
		name         string
		webSearchRaw string
		wantEndpoint string
	}{
		{
			name:         "relative endpoint",
			webSearchRaw: `,"web_search":{"endpoint":"/v1/web_search"}`,
			wantEndpoint: "https://llm.int.exe.xyz/v1/web_search",
		},
		{
			name:         "omitted",
			webSearchRaw: "",
		},
		{
			name:         "cross-origin endpoint rejected",
			webSearchRaw: `,"web_search":{"endpoint":"http://127.0.0.1:9999/v1/web_search"}`,
			wantEndpoint: "",
		},
		{
			name:         "same-origin absolute endpoint accepted",
			webSearchRaw: `,"web_search":{"endpoint":"https://llm.int.exe.xyz/custom/web_search"}`,
			wantEndpoint: "https://llm.int.exe.xyz/custom/web_search",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			catalogJSON := `{"schema_version":1,"models":[{"id":"fireworks/test-model","provider":"fireworks","native_id":"test-model","apis":["openai_chat"]}]` + tc.webSearchRaw + `}`
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				var body string
				switch req.URL.Host + req.URL.Path {
				case "reflection.int.exe.xyz/integrations":
					body = `{"integrations":[{"name":"llm","type":"llm"}]}`
				case "llm.int.exe.xyz/models.json":
					body = catalogJSON
				default:
					t.Fatalf("unexpected request: %s", req.URL.String())
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			})}

			result := discoverLLMIntegrations(t.Context(), client, slog.New(slog.NewTextHandler(io.Discard, nil)), testProdExeEnv(t))
			if !result.Found || len(result.Integrations) != 1 {
				t.Fatalf("unexpected discovery result: %+v", result)
			}
			integ := result.Integrations[0]
			built := Build(models.All(), []Source{LLMIntegration(integ, "")}, client, nil)
			if len(built) != 1 {
				t.Fatalf("built len = %d, want 1", len(built))
			}
			mgr, err := models.NewManager(&models.Config{Models: built})
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			svc, err := mgr.GetService(built[0].ID)
			if err != nil {
				t.Fatalf("GetService: %v", err)
			}
			checker, ok := svc.(webSearchEndpointChecker)
			if !ok {
				t.Fatalf("service %T does not implement WebSearchEndpoint()", svc)
			}
			if ep := checker.WebSearchEndpoint(); ep != tc.wantEndpoint {
				t.Fatalf("WebSearchEndpoint() = %q, want %q", ep, tc.wantEndpoint)
			}
		})
	}
}

func TestBuildWebSearchUpdatesServiceRevision(t *testing.T) {
	baseCfg := func(ep string) *LLMIntegrationConfig {
		return &LLMIntegrationConfig{
			Name: "llm", Host: "llm.int.exe.xyz", URL: "https://llm.int.exe.xyz",
			Models: []IntegrationModel{{
				ID: "fireworks/test-model", Provider: "fireworks",
				NativeID: "test-model", APIs: []string{"openai_chat"},
			}},
			WebSearchEndpoint: ep,
		}
	}
	bOmitted := Build(models.All(), []Source{LLMIntegration(baseCfg(""), "")}, &http.Client{}, nil)
	bEnabled := Build(models.All(), []Source{LLMIntegration(baseCfg("https://llm.int.exe.xyz/v1/web_search"), "")}, &http.Client{}, nil)

	if bOmitted[0].ServiceRevision == bEnabled[0].ServiceRevision {
		t.Fatal("expected ServiceRevision to change when web search endpoint is enabled")
	}
}
