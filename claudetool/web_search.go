package claudetool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"shelley.exe.dev/llm"
)

// WebSearchEndpointProvider is an optional interface implemented by llm.Service
// instances whose source advertises a generic POST web search endpoint.
type WebSearchEndpointProvider interface {
	WebSearchEndpoint() string
}

// WebSearchTool queries a generic HTTP POST web search endpoint and returns
// normalized search results. It is backend-agnostic.
type WebSearchTool struct {
	Endpoint   string
	HTTPClient *http.Client
}

const (
	webSearchToolName        = "web_search"
	webSearchToolDescription = `Search the web for up-to-date information. Returns relevant titles, URLs, publication dates, and snippets.`
	webSearchToolInputSchema = `{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "Search query"
    },
    "queries": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Optional list of up to 5 related search queries to run together"
    },
    "max_results": {
      "type": "integer",
      "description": "Maximum number of results to return (default 10, max 10)"
    },
    "include_domains": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Optional domains to restrict results to (e.g. [\"go.dev\"])"
    },
    "exclude_domains": {
      "type": "array",
      "items": { "type": "string" },
      "description": "Optional domains to exclude from results"
    }
  }
}`

	webSearchHTTPTimeout        = 30 * time.Second
	webSearchMaxResponseBytes   = 4 * 1024 * 1024
	webSearchMaxSnippetRunes    = 2000
	webSearchMaxTotalTextRunes  = 24000
	webSearchMaxErrorBodyLength = 300
)

type webSearchInput struct {
	Query          string   `json:"query,omitempty"`
	Queries        []string `json:"queries,omitempty"`
	MaxResults     int      `json:"max_results,omitempty"`
	IncludeDomains []string `json:"include_domains,omitempty"`
	ExcludeDomains []string `json:"exclude_domains,omitempty"`
}

// WebSearchResult is one search hit returned by the generic web search endpoint.
type WebSearchResult struct {
	Title         string `json:"title,omitempty"`
	URL           string `json:"url"`
	Snippet       string `json:"snippet,omitempty"`
	PublishedDate string `json:"published_date,omitempty"`
}

// WebSearchDisplay is stored as the UI display payload for web_search tool calls.
type WebSearchDisplay struct {
	Results []WebSearchResult `json:"results"`
}

type webSearchResponse struct {
	Results []WebSearchResult `json:"results"`
}

// Tool returns the llm.Tool definition for WebSearchTool.
func (w *WebSearchTool) Tool() *llm.Tool {
	return &llm.Tool{
		Name:        webSearchToolName,
		Description: webSearchToolDescription,
		InputSchema: llm.MustSchema(webSearchToolInputSchema),
		Run:         w.Run,
	}
}

// Run executes a search request against w.Endpoint.
func (w *WebSearchTool) Run(ctx context.Context, raw json.RawMessage) llm.ToolOut {
	if strings.TrimSpace(w.Endpoint) == "" {
		return llm.ErrorToolOut(fmt.Errorf("web search endpoint is not configured"))
	}
	var input webSearchInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return llm.ErrorToolOut(fmt.Errorf("invalid web_search input: %w", err))
	}

	var queries []string
	if q := strings.TrimSpace(input.Query); q != "" {
		queries = append(queries, q)
	}
	for _, q := range input.Queries {
		if q = strings.TrimSpace(q); q != "" && !slices.Contains(queries, q) {
			queries = append(queries, q)
		}
	}
	if len(queries) == 0 {
		return llm.ErrorToolOut(fmt.Errorf("web_search requires a non-empty query or queries"))
	}
	if len(queries) > 5 {
		queries = queries[:5]
	}

	payload := webSearchInput{
		MaxResults:     input.MaxResults,
		IncludeDomains: input.IncludeDomains,
		ExcludeDomains: input.ExcludeDomains,
	}
	if len(queries) == 1 {
		payload.Query = queries[0]
	} else {
		payload.Queries = queries
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return llm.ErrorToolOut(fmt.Errorf("marshal web_search request: %w", err))
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, w.Endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return llm.ErrorToolOut(fmt.Errorf("create web_search request: %w", err))
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/json")

	client := w.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: webSearchHTTPTimeout}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return llm.ErrorToolOut(fmt.Errorf("web_search request failed: %w", err))
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, webSearchMaxResponseBytes+1))
	if err != nil {
		return llm.ErrorToolOut(fmt.Errorf("read web_search response: %w", err))
	}
	if len(respBytes) > webSearchMaxResponseBytes {
		return llm.ErrorToolOut(fmt.Errorf("web_search response exceeded size limit"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := truncateWebSearchRunes(strings.TrimSpace(string(respBytes)), webSearchMaxErrorBodyLength)
		if msg != "" {
			return llm.ErrorToolOut(fmt.Errorf("web_search returned HTTP %d: %s", resp.StatusCode, msg))
		}
		return llm.ErrorToolOut(fmt.Errorf("web_search returned HTTP %d", resp.StatusCode))
	}

	var parsed webSearchResponse
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return llm.ErrorToolOut(fmt.Errorf("decode web_search response: %w", err))
	}
	results := make([]WebSearchResult, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		r.URL = sanitizeWebSearchHTTPURL(r.URL)
		if r.URL == "" && strings.TrimSpace(r.Title) == "" && strings.TrimSpace(r.Snippet) == "" {
			continue
		}
		results = append(results, r)
	}

	return llm.ToolOut{
		LLMContent: llm.TextContent(formatWebSearchResults(results)),
		Display:    WebSearchDisplay{Results: results},
	}
}

func sanitizeWebSearchHTTPURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return ""
	}
	return u.String()
}

func truncateWebSearchRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i]
		}
		n++
	}
	return s
}

func formatWebSearchResults(results []WebSearchResult) string {
	if len(results) == 0 {
		return "No search results found."
	}
	var b strings.Builder
	totalRunes := 0
	for i, r := range results {
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = r.URL
		}
		var entry strings.Builder
		fmt.Fprintf(&entry, "%d. %s\n", i+1, title)
		if r.URL != "" {
			fmt.Fprintf(&entry, "   URL: %s\n", r.URL)
		}
		if d := strings.TrimSpace(r.PublishedDate); d != "" {
			fmt.Fprintf(&entry, "   Published: %s\n", d)
		}
		if s := truncateRunes(strings.TrimSpace(r.Snippet), webSearchMaxSnippetRunes); s != "" {
			fmt.Fprintf(&entry, "   %s\n", strings.ReplaceAll(s, "\n", "\n   "))
		}
		entryStr := entry.String()
		entryRunes := len([]rune(entryStr))
		if i > 0 && totalRunes+entryRunes > webSearchMaxTotalTextRunes {
			fmt.Fprintf(&b, "\n(%d more results omitted for brevity)\n", len(results)-i)
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(entryStr)
		totalRunes += entryRunes
	}
	return strings.TrimRight(b.String(), "\n")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
