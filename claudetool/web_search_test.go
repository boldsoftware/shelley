package claudetool

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"shelley.exe.dev/llm"
)

func TestWebSearchToolRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
		var req webSearchInput
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode req: %v", err)
		}
		if req.Query != "" || !slices.Equal(req.Queries, []string{"golang 1.26", "go release notes"}) || req.MaxResults != 5 {
			t.Errorf("unexpected req: %+v", req)
		}
		if len(req.IncludeDomains) != 1 || req.IncludeDomains[0] != "go.dev" {
			t.Errorf("include_domains = %v", req.IncludeDomains)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"results":[{"title":"Go 1.26","url":"https://go.dev/doc/go1.26","snippet":"Release highlights.","published_date":"2026-02-15"}]}`)
	}))
	defer srv.Close()

	tool := &WebSearchTool{Endpoint: srv.URL, HTTPClient: srv.Client()}
	out := tool.Run(t.Context(), json.RawMessage(`{"query":"golang 1.26","queries":["go release notes"],"max_results":5,"include_domains":["go.dev"]}`))
	if out.Error != nil {
		t.Fatalf("unexpected error: %v", out.Error)
	}
	if len(out.LLMContent) != 1 {
		t.Fatalf("LLMContent len = %d, want 1", len(out.LLMContent))
	}
	text := out.LLMContent[0].Text
	if !strings.Contains(text, "Go 1.26") || !strings.Contains(text, "https://go.dev/doc/go1.26") || !strings.Contains(text, "Release highlights.") {
		t.Fatalf("unexpected formatted text:\n%s", text)
	}
	disp, ok := out.Display.(WebSearchDisplay)
	if !ok || len(disp.Results) != 1 || disp.Results[0].URL != "https://go.dev/doc/go1.26" {
		t.Fatalf("unexpected display: %#v", out.Display)
	}

	// Empty query fails cleanly.
	out = tool.Run(t.Context(), json.RawMessage(`{}`))
	if out.Error == nil {
		t.Fatal("expected error for empty query")
	}

	// Upstream HTTP error returns tool error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "web search is disabled", http.StatusForbidden)
	}))
	defer errSrv.Close()
	errTool := &WebSearchTool{Endpoint: errSrv.URL, HTTPClient: errSrv.Client()}
	out = errTool.Run(t.Context(), json.RawMessage(`{"query":"test"}`))
	if out.Error == nil || !strings.Contains(out.Error.Error(), "403") {
		t.Fatalf("expected 403 error, got %v", out.Error)
	}
}

func TestWebSearchToolSendsEachQueryOnce(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		want        []string
	}{
		{"query only", `{"query":"a"}`, []string{"a"}},
		{"queries only", `{"queries":["a","b"]}`, []string{"a", "b"}},
		{"query repeated in queries", `{"query":"a","queries":["a","b","c","d","e"]}`, []string{"a", "b", "c", "d", "e"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got webSearchInput
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				io.WriteString(w, `{"results":[]}`)
			}))
			defer srv.Close()

			tool := &WebSearchTool{Endpoint: srv.URL, HTTPClient: srv.Client()}
			if out := tool.Run(t.Context(), json.RawMessage(tt.input)); out.Error != nil {
				t.Fatal(out.Error)
			}
			var sent []string
			if got.Query != "" {
				sent = append(sent, got.Query)
			}
			sent = append(sent, got.Queries...)
			if !slices.Equal(sent, tt.want) {
				t.Fatalf("sent queries %q (query=%q queries=%q), want %q", sent, got.Query, got.Queries, tt.want)
			}
			if len(tt.want) == 1 && (got.Query != tt.want[0] || len(got.Queries) != 0) {
				t.Fatalf("single query should use query field only: query=%q queries=%q", got.Query, got.Queries)
			}
			if len(tt.want) > 1 && (got.Query != "" || !slices.Equal(got.Queries, tt.want)) {
				t.Fatalf("multi query should use queries field only: query=%q queries=%q", got.Query, got.Queries)
			}
		})
	}
}

func TestWebSearchToolSanitizesNonHTTPURLs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[
			{"title":"XSS","url":"javascript:alert(1)","snippet":"bad"},
			{"title":"Safe","url":"https://go.dev","snippet":"good"}
		]}`))
	}))
	defer srv.Close()

	tool := (&WebSearchTool{Endpoint: srv.URL, HTTPClient: srv.Client()}).Tool()
	out := tool.Run(t.Context(), json.RawMessage(`{"query":"go"}`))
	if out.Error != nil {
		t.Fatalf("unexpected error: %v", out.Error)
	}
	disp, ok := out.Display.(WebSearchDisplay)
	if !ok || len(disp.Results) != 2 {
		t.Fatalf("unexpected display: %#v", out.Display)
	}
	if disp.Results[0].URL != "" {
		t.Fatalf("javascript URL was not stripped: %q", disp.Results[0].URL)
	}
	if disp.Results[1].URL != "https://go.dev" {
		t.Fatalf("safe URL altered: %q", disp.Results[1].URL)
	}
}

type webSearchAwareMockService struct {
	provider          string
	serverSideCapable bool
	endpoint          string
}

func (m *webSearchAwareMockService) Do(_ context.Context, _ *llm.Request) (*llm.Response, error) {
	return nil, nil
}
func (m *webSearchAwareMockService) TokenContextWindow() int { return 100000 }
func (m *webSearchAwareMockService) MaxImageDimension() int  { return 0 }
func (m *webSearchAwareMockService) MaxImageBytes() int      { return 0 }
func (m *webSearchAwareMockService) Provider() string        { return m.provider }
func (m *webSearchAwareMockService) SupportsImages() bool    { return true }
func (m *webSearchAwareMockService) SupportsServerSideWebSearch() bool {
	return m.serverSideCapable
}

func (m *webSearchAwareMockService) WebSearchEndpoint() string {
	return m.endpoint
}

type mockSingleServiceProvider struct {
	svc llm.Service
}

func (p *mockSingleServiceProvider) GetService(string) (llm.Service, error) { return p.svc, nil }

func (p *mockSingleServiceProvider) GetWorkhorseService(string) (llm.Service, error) {
	return p.svc, nil
}

func (p *mockSingleServiceProvider) GetAvailableModels() []string { return []string{"m"} }

func TestNewToolSet_GenericWebSearchPrecedence(t *testing.T) {
	countWebSearch := func(ts *ToolSet) (clientSide, serverSide int) {
		for _, tool := range ts.Tools() {
			if tool.Name == "web_search" {
				if tool.ServerSide {
					serverSide++
				} else {
					clientSide++
				}
			}
		}
		return clientSide, serverSide
	}

	t.Run("native server-side web_search takes precedence over generic endpoint", func(t *testing.T) {
		for _, provider := range []string{"anthropic", "openai", "gemini"} {
			svc := &webSearchAwareMockService{
				provider:          provider,
				serverSideCapable: true,
				endpoint:          "https://llm.int.exe.xyz/v1/web_search",
			}
			ts := NewToolSet(t.Context(), ToolSetConfig{
				LLMProvider: &mockSingleServiceProvider{svc: svc},
				ModelID:     "m",
				WorkingDir:  "/test",
			})
			c, s := countWebSearch(ts)
			if c != 0 || s != 1 {
				t.Fatalf("%s: got client=%d server=%d, want 0, 1", provider, c, s)
			}
		}
	})

	t.Run("generic endpoint enables web_search on non-server-side providers", func(t *testing.T) {
		svc := &webSearchAwareMockService{
			provider:          "fireworks",
			serverSideCapable: false,
			endpoint:          "https://llm.int.exe.xyz/v1/web_search",
		}
		ts := NewToolSet(t.Context(), ToolSetConfig{
			LLMProvider: &mockSingleServiceProvider{svc: svc},
			ModelID:     "m",
			WorkingDir:  "/test",
		})
		c, s := countWebSearch(ts)
		if c != 1 || s != 0 {
			t.Fatalf("got client=%d server=%d, want 1, 0", c, s)
		}
	})

	t.Run("omitted endpoint keeps native server-side web_search and omits generic tool", func(t *testing.T) {
		antSvc := &webSearchAwareMockService{
			provider:          "anthropic",
			serverSideCapable: true,
		}
		ts := NewToolSet(t.Context(), ToolSetConfig{
			LLMProvider: &mockSingleServiceProvider{svc: antSvc},
			ModelID:     "m",
			WorkingDir:  "/test",
		})
		c, s := countWebSearch(ts)
		if c != 0 || s != 1 {
			t.Fatalf("anthropic: got client=%d server=%d, want 0, 1", c, s)
		}

		fwSvc := &webSearchAwareMockService{
			provider:          "fireworks",
			serverSideCapable: false,
		}
		ts = NewToolSet(t.Context(), ToolSetConfig{
			LLMProvider: &mockSingleServiceProvider{svc: fwSvc},
			ModelID:     "m",
			WorkingDir:  "/test",
		})
		c, s = countWebSearch(ts)
		if c != 0 || s != 0 {
			t.Fatalf("fireworks: got client=%d server=%d, want 0, 0", c, s)
		}
	})

	t.Run("tool override off disables generic web_search", func(t *testing.T) {
		svc := &webSearchAwareMockService{
			provider: "fireworks",
			endpoint: "https://llm.int.exe.xyz/v1/web_search",
		}
		ts := NewToolSet(t.Context(), ToolSetConfig{
			LLMProvider:   &mockSingleServiceProvider{svc: svc},
			ModelID:       "m",
			WorkingDir:    "/test",
			ToolOverrides: map[string]string{"web_search": "off"},
		})
		c, s := countWebSearch(ts)
		if c != 0 || s != 0 {
			t.Fatalf("got client=%d server=%d, want 0, 0", c, s)
		}
	})
}
