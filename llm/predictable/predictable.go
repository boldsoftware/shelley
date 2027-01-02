package predictable

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"shelley.exe.dev/llm"
)

// Constants for the "inline image" demo pattern. The service first writes a
// tiny PNG into the conversation working directory via bash, then references it
// with relative-path markdown so the UI renders it through the per-message file
// endpoint (server/message_file.go).
const (
	inlineImagePath     = "shelley-inline-image-demo.png"
	inlineImageSentinel = "SHELLEY_INLINE_IMAGE_DEMO"
	// A small (48x48) four-color PNG so the demo image is actually visible in
	// the UI (a 1x1 pixel would render but be invisible).
	inlineImagePNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAADAAAAAwCAIAAADYYG7QAAAAS0lEQVR42u3OMQ0AIAwAsMlBxEQgBznImQiUcGFiH00qoHEyW+Q+LUJISEhISEhISEhISOiz0K3RYtZqISQkJCQkJCQkJCQk9FnoAQiSrlPnJLTeAAAAAElFTkSuQmCC"
)

// Constants for the "screenshot image" demo pattern, the same idea one
// directory over: the file is written where the real screenshot tool writes and
// referenced by absolute path, which is outside every conversation's working
// directory -- the case that used to be refused, so it is the one worth holding
// down in the browser.
//
// The directory is spelled out rather than taken from claudetool/browse: this
// package is reachable from the root module (cmd/e3e -> loop), whose go.sum
// does not carry browse's chromedp dependencies, so importing it there breaks
// the build for a test fixture's benefit.
const (
	screenshotImageDir      = "/tmp/shelley-screenshots"
	screenshotImagePath     = screenshotImageDir + "/shelley-screenshot-demo.png"
	screenshotImageSentinel = "SHELLEY_SCREENSHOT_IMAGE_DEMO"
)

// requestMentions reports whether any message in the request contains the given
// substring (across text and tool-result content).
func requestMentions(req *llm.Request, needle string) bool {
	for _, m := range req.Messages {
		for _, c := range m.Content {
			if strings.Contains(c.Text, needle) {
				return true
			}
			for _, tr := range c.ToolResult {
				if strings.Contains(tr.Text, needle) {
					return true
				}
			}
		}
	}
	return false
}

// Service is an LLM service that returns predictable responses for testing.
//
// To add new test patterns, update the Do() method directly by adding cases to the switch
// statement or new prefix checks. Do not extend or wrap this service - modify it in place.
// Available patterns include:
//   - "echo: <text>" - echoes the text back
//   - "stream: <text>" - echoes the text back, streamed slowly enough for a
//     client to see it grow
//   - "stream <total>/<every>: <text>" - the same, growing evenly over
//     <total>, every <every> ("stream 3s/50ms: ..."), as a test asks
//   - "stream until <gate>: <text>" - the same, its first half at once and
//     the rest once any conversation says "release: <gate>"
//   - Shelley's <background_job> completion notice - a short acknowledgement
//   - "bash: <command>" - triggers bash tool with command
//   - "bash-bg: <command>" - triggers bash tool with background=true
//   - "bash@<ssh_target>: <command>", "bash-bg@<ssh_target>: <command>" - the
//     same, with an ssh_target (the VM's name, or localhost for this
//     machine, for a conversation with a VM)
//   - "think: <thoughts>" - returns response with extended thinking content
//   - "subagent: <slug> <prompt>" - triggers subagent tool
//   - "change_dir: <path>" - triggers change_dir tool
//   - "delay: <seconds>" - delays response by specified seconds
//   - "cache: <read> <write>" - reports a prompt of that many cache read and
//     cache write tokens, and no others
//   - "fail <error>" - emits a retry warning and returns a failure
//   - See Do() method for complete list of supported patterns
type Service struct {
	mu sync.Mutex
	// Recent requests for testing inspection
	recentRequests []*llm.Request
	warmRequests   []*llm.Request
	responseDelay  time.Duration
	// verdictAsked holds the replies saying "(no verdict at first)" that a
	// turn-end request has asked about.
	verdictAsked map[string]bool
}

// CacheTTL matches Anthropic's default cache lifetime.
func (s *Service) CacheTTL() time.Duration { return 5 * time.Minute }

// WarmCache records req and reports it as fully read from cache.
func (s *Service) WarmCache(ctx context.Context, req *llm.Request) (llm.Usage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.warmRequests = append(s.warmRequests, req)
	return llm.Usage{CacheReadInputTokens: 1024}, nil
}

// WarmRequests returns the requests WarmCache received.
func (s *Service) WarmRequests() []*llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*llm.Request(nil), s.warmRequests...)
}

// NewService creates a new predictable LLM service
func NewService() *Service {
	svc := &Service{}

	if delayEnv := os.Getenv("PREDICTABLE_DELAY_MS"); delayEnv != "" {
		if ms, err := strconv.Atoi(delayEnv); err == nil && ms > 0 {
			svc.responseDelay = time.Duration(ms) * time.Millisecond
		}
	}

	return svc
}

func (s *Service) Provider() string { return "builtin" }

// SupportsImages reports that the predictable service accepts image inputs
// (it returns image dimensions in its synthetic responses).
func (s *Service) SupportsImages() bool { return true }

// MaxImageDimension returns the maximum allowed image dimension.
func (s *Service) MaxImageDimension() int {
	return 2000
}

// MaxImageBytes returns the maximum allowed encoded image size in bytes.
func (s *Service) MaxImageBytes() int {
	return 5 * 1024 * 1024
}

// Do processes a request and returns a predictable response based on the input text
func (s *Service) Do(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	// Store request for testing inspection
	s.mu.Lock()
	delay := s.responseDelay
	s.recentRequests = append(s.recentRequests, req)
	// Keep only last 10 requests
	if len(s.recentRequests) > 10 {
		s.recentRequests = s.recentRequests[len(s.recentRequests)-10:]
	}
	s.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Calculate input token count based on the request content
	inputTokens := s.countRequestTokens(req)

	// Extract the text content from the last user message
	var inputText string
	var appContext []string
	var hasToolResult bool
	if len(req.Messages) > 0 {
		lastMessage := req.Messages[len(req.Messages)-1]
		if lastMessage.Role == llm.MessageRoleUser {
			for _, content := range lastMessage.Content {
				switch {
				case content.Type == llm.ContentTypeText && isAppContext(content):
					appContext = append(appContext, content.Text)
				case content.Type == llm.ContentTypeText:
					inputText = strings.TrimSpace(content.Text)
				case content.Type == llm.ContentTypeToolResult:
					hasToolResult = true
				}
			}
		}
	}
	// Shelley's notice that a background job finished: before unwrapping, so
	// text a user typed (inside its own envelope) isn't taken for one. Other
	// notices (a lost job) get the fallback, as any message it doesn't know.
	if strings.HasPrefix(inputText, "<background_job ") && strings.Contains(inputText, " finished: ") {
		return s.makeResponse("Noted: the background job finished.", inputTokens), nil
	}
	// The real LLM sees the sequence marker or the parent's provenance; for
	// this test fixture, unwrap the text so its deterministic commands still
	// work in channel chats and subagents.
	if strings.HasPrefix(inputText, "<external_message ") || strings.HasPrefix(inputText, "<user_message ") || strings.HasPrefix(inputText, "<parent_message ") || strings.HasPrefix(inputText, "<slack_") {
		var external struct {
			SequenceID int64  `xml:"sequence_id,attr"`
			Text       string `xml:",chardata"`
		}
		if err := xml.Unmarshal([]byte(inputText), &external); err != nil {
			return nil, fmt.Errorf("decode external message: %w", err)
		}
		inputText = strings.TrimSpace(external.Text)
	}
	// A dictated message's commands work too.
	inputText = strings.TrimSpace(strings.TrimSuffix(inputText, "(dictated)"))

	if strings.HasPrefix(inputText, "<turn_end_request>") {
		return s.makeTurnEndResponse(req, inputText, inputTokens), nil
	}

	// A conversation's title: its first message, as a model would sum it up
	// (the server makes it a slug), so each conversation's title is its own.
	if _, after, ok := strings.Cut(inputText, "<SOURCE_MESSAGE>"); ok {
		source, _, _ := strings.Cut(after, "</SOURCE_MESSAGE>")
		return s.makeResponse(strings.TrimSpace(source), inputTokens), nil
	}

	if id, ok := idleNudgeFirstRow(req); ok {
		if strings.Contains(req.Messages[len(req.Messages)-1].Content[0].Text, "Keep everything.") {
			return s.makeToolResponse("compact_in_place", json.RawMessage(`{"action":"skip"}`), inputTokens), nil
		}
		input, _ := json.Marshal(map[string]any{"action": "compact", "collapse": []map[string]string{{"from": id, "to": id, "note": "IDLE NOTE"}}})
		return s.makeToolResponse("compact_in_place", input, inputTokens), nil
	}

	// If the message is purely a tool result (no text), acknowledge it and end turn.
	if hasToolResult && inputText == "" {
		// Special case: if we previously wrote the inline-image demo file via
		// bash, now reference it with markdown so the UI renders it through the
		// per-message file endpoint. This exercises the full local-image path:
		// model emits ![](relative/path) -> frontend rewrites -> server serves.
		if requestMentions(req, inlineImageSentinel) {
			return s.makeResponse(
				"Here is the generated image:\n\n![demo image]("+inlineImagePath+")\n\nGenerated locally and served from the conversation working directory.",
				inputTokens,
			), nil
		}
		if requestMentions(req, screenshotImageSentinel) {
			return s.makeResponse(
				"Verified against the real product:\n\n![demo screenshot]("+screenshotImagePath+")\n\nServed from the screenshot directory, outside the working directory.",
				inputTokens,
			), nil
		}
		return s.makeResponse("Done.", inputTokens), nil
	}

	// Handle input using case statements
	switch inputText {
	case "hello":
		return s.makeResponse("Well, hi there!", inputTokens), nil

	case "Hello":
		return s.makeResponse("Hello! I'm Shelley, your AI assistant. How can I help you today?", inputTokens), nil

	case "Create an example":
		return s.makeThinkingResponse("I'll create a simple example for you.", inputTokens), nil

	case "screenshot":
		// Trigger a screenshot of the current page
		return s.makeScreenshotToolResponse("", inputTokens), nil

	case "wide tables":
		return s.makeResponse(wideTablesMarkdown, inputTokens), nil

	case "web search", "citations":
		// Reproduce the Anthropic server-side web-search shape: a server_tool_use
		// block, a web_search_tool_result block, then MANY short text blocks
		// (prose interleaved with cited quotes). Used to exercise the citation
		// coalescing in the UI (adjacent text blocks merge into one paragraph and
		// citations render as inline source markers).
		return s.makeWebSearchCitationsResponse(inputTokens), nil

	case "gemini grounded search":
		resp := s.makeResponse("🏟 Paris hosted. Los Angeles follows.", inputTokens)
		answer := resp.Content[0]
		answer.Citations = json.RawMessage(`[{"type":"google_grounding","url":"https://example.org/paris","end_utf16":16},{"type":"google_grounding","url":"https://example.org/la","end_utf16":37}]`)
		resp.Content = []llm.Content{
			{Type: llm.ContentTypeServerToolUse, ID: "search-1", ToolName: "web_search", ToolInput: json.RawMessage(`{"queries":["Olympic hosts"]}`)},
			{Type: llm.ContentTypeWebSearchToolResult, ToolUseID: "search-1", ToolResult: []llm.Content{{Type: llm.ContentTypeText, GoogleSearchSuggestions: "<p>Olympic hosts</p>"}}},
			answer,
		}
		return resp, nil

	case "web search without results":
		return s.makeWebSearchWithoutResultsResponse(inputTokens), nil

	case "demo read_code":
		return s.makeToolResponse("read_code", json.RawMessage(`{"searches":[{"query":"readCodeName","path":"claudetool/read_code.go","context":2}],"reads":[{"path":"go.mod","from":1,"to":5}]}`), inputTokens), nil

	case "tool smorgasbord":
		// Return a response with all tool types for testing
		resp := s.makeToolSmorgasbordResponse(inputTokens)
		for _, tool := range req.Tools {
			if tool.Name == "read_logs" {
				resp.Content = append(resp.Content, llm.Content{
					ID: "demo-rollout-logs", Type: llm.ContentTypeToolUse,
					ToolName: "read_logs", ToolInput: json.RawMessage(`{"args":["--rollout","42"]}`),
				})
			}
		}
		return resp, nil

	case "app context?":
		// What views asked the model to know with this message, as is.
		if len(appContext) == 0 {
			return s.makeResponse("no app context", inputTokens), nil
		}
		return s.makeResponse("```\n"+strings.Join(appContext, "\n")+"\n```", inputTokens), nil

	case "echo: foo":
		return s.makeResponse("foo", inputTokens), nil

	case "patch fail":
		// Trigger a patch that will fail (file doesn't exist)
		return s.makePatchToolResponse("/nonexistent/file/that/does/not/exist.txt", inputTokens), nil

	case "patch success":
		// Trigger a patch that will succeed (using overwrite, which creates the file)
		return s.makePatchToolResponseOverwrite("/tmp/test-patch-success.txt", inputTokens), nil

	case "big patch":
		// A tall patch whose rendered @pierre/diffs output is many viewports
		// high. Used by the scroll tests: diffs hydrate asynchronously (worker
		// tokenization, then shadow DOM), so a tall one grows the message list
		// well after the message itself lands, which is exactly the sequence
		// that autoscroll has to keep up with.
		return s.makeBigPatchToolResponse(inputTokens), nil

	case "patch bad json":
		// Trigger a patch with malformed JSON (simulates Anthropic sending invalid JSON)
		return s.makeMalformedPatchToolResponse(inputTokens), nil

	case "patch stringified":
		// The patches array JSON-encoded inside a string, as models
		// sometimes send it; the loop coerces it to the schema's array.
		return s.makeStringifiedPatchToolResponse(inputTokens), nil

	case "maxTokens":
		// Simulate a max_tokens truncation
		return s.makeMaxTokensResponse("This is a truncated response that was cut off mid-sentence because the output token limit was", inputTokens), nil

	case "refusal":
		// Simulate a stop_reason=refusal response (model declines mid-turn,
		// often after producing only thinking and no visible content).
		return s.makeRefusalResponse(inputTokens), nil

	default:
		// Handle pattern-based inputs
		if text, ok := strings.CutPrefix(inputText, "echo: "); ok {
			return s.makeResponse(text, inputTokens), nil
		}

		// The same reply as "echo:", streamed first. Every other reply is
		// returned without streaming: many tests take a turn's timing from
		// this model.
		if text, ok := strings.CutPrefix(inputText, "stream: "); ok {
			if err := streamText(ctx, req, text, streamTotal, streamEvery); err != nil {
				return nil, err
			}
			return s.makeResponse(text, inputTokens), nil
		}
		if spec, text, ok := strings.Cut(inputText, ": "); ok && strings.HasPrefix(spec, "stream until ") {
			if err := streamGated(ctx, req, text, strings.TrimPrefix(spec, "stream until ")); err != nil {
				return nil, err
			}
			return s.makeResponse(text, inputTokens), nil
		}
		if name, ok := strings.CutPrefix(inputText, "release: "); ok {
			release(name)
			return s.makeResponse("Released "+name+".", inputTokens), nil
		}
		if total, every, text, ok := timedStream(inputText); ok {
			if err := streamText(ctx, req, text, total, every); err != nil {
				return nil, err
			}
			return s.makeResponse(text, inputTokens), nil
		}

		if prefix, cmd, ok := strings.Cut(inputText, ": "); ok && strings.HasPrefix(prefix, "bash") {
			prefix, cwd, _ := strings.Cut(prefix, " in ")
			name, target, hasTarget := strings.Cut(prefix, "@")
			if name == "bash" || name == "bash-bg" {
				var sshTarget *string
				if hasTarget {
					sshTarget = &target
				}
				return s.makeBashToolResponse(cmd, name == "bash-bg", sshTarget, cwd, inputTokens), nil
			}
		}

		// output_html: PATH [with LIBRARY] [artifact ID] [backend COMMAND]
		if rest, ok := strings.CutPrefix(inputText, "output_html: "); ok {
			rest, backend, _ := strings.Cut(rest, " backend ")
			rest, artifact, _ := strings.Cut(rest, " artifact ")
			path, library, _ := strings.Cut(rest, " with ")
			input := map[string]any{"path": path, "title": "Predictable view"}
			if artifact != "" {
				input["artifact_id"] = artifact
			}
			if backend != "" {
				input["backend"] = backend
			}
			if library != "" {
				input["libraries"] = []string{library}
			}
			b, _ := json.Marshal(input)
			return s.makeToolResponse("output_html", b, inputTokens), nil
		}

		if thoughts, ok := strings.CutPrefix(inputText, "think: "); ok {
			return s.makeThinkingResponse(thoughts, inputTokens), nil
		}

		if filePath, ok := strings.CutPrefix(inputText, "patch: "); ok {
			return s.makePatchToolResponse(filePath, inputTokens), nil
		}

		if rest, ok := strings.CutPrefix(inputText, "fail "); ok {
			errorMsg := strings.TrimSpace(rest)
			if req.OnRetry != nil {
				req.OnRetry(llm.RetryEvent{Attempt: 1, Sleep: 5 * time.Second, Err: errorMsg, Provider: "predictable", Model: "predictable-v1"})
			}
			return nil, fmt.Errorf("predictable failure: %s", errorMsg)
		}

		if errorMsg, ok := strings.CutPrefix(inputText, "error: "); ok {
			return nil, fmt.Errorf("predictable error: %s", errorMsg)
		}

		if rest, ok := strings.CutPrefix(inputText, "screenshot: "); ok {
			selector := strings.TrimSpace(rest)
			return s.makeScreenshotToolResponse(selector, inputTokens), nil
		}

		if input, ok := strings.CutPrefix(inputText, "subagent_json: "); ok {
			return s.makeToolResponse("subagent", json.RawMessage(input), inputTokens), nil
		}
		if rest, ok := strings.CutPrefix(inputText, "subagent: "); ok {
			// Format: "subagent: <slug> <prompt>"
			parts := strings.SplitN(rest, " ", 2)
			slug := parts[0]
			prompt := "do the task"
			if len(parts) > 1 {
				prompt = parts[1]
			}
			return s.makeSubagentToolResponse(slug, prompt, inputTokens), nil
		}

		if rest, ok := strings.CutPrefix(inputText, "cache: "); ok {
			var read, write uint64
			if _, err := fmt.Sscan(rest, &read, &write); err != nil {
				return nil, fmt.Errorf("predictable cache: want \"<read> <write>\": %w", err)
			}
			resp := s.makeResponse("Done.", 0)
			resp.Usage.CacheReadInputTokens = read
			resp.Usage.CacheCreationInputTokens = write
			return resp, nil
		}

		if text, ok := strings.CutPrefix(inputText, "markdown: "); ok {
			return s.makeResponse(text, inputTokens), nil
		}

		if inputText == "inline image" {
			// Write a tiny valid PNG to the working directory, then (next turn)
			// reference it in markdown. The sentinel lets us recognize the
			// follow-up tool result.
			cmd := fmt.Sprintf(
				"printf %%s %q | base64 -d > %s && echo %s",
				inlineImagePNGBase64, inlineImagePath, inlineImageSentinel,
			)
			return s.makeBashToolResponse(cmd, false, nil, "", inputTokens), nil
		}

		if inputText == "screenshot image" {
			// Same as "inline image", but written where the screenshot tool
			// writes and referenced absolutely, so the follow-up turn exercises
			// serving a file from outside the conversation's directory.
			cmd := fmt.Sprintf(
				"mkdir -p %s && printf %%s %q | base64 -d > %s && echo %s",
				screenshotImageDir, inlineImagePNGBase64, screenshotImagePath, screenshotImageSentinel,
			)
			return s.makeBashToolResponse(cmd, false, nil, "", inputTokens), nil
		}

		if text, ok := strings.CutPrefix(inputText, "message_parent_final: "); ok {
			return s.makeMessageParentToolResponse(text, true, inputTokens), nil
		}

		if text, ok := strings.CutPrefix(inputText, "message_parent: "); ok {
			return s.makeMessageParentToolResponse(text, false, inputTokens), nil
		}

		if input, ok := strings.CutPrefix(inputText, "compact_in_place: "); ok {
			return s.makeToolResponse("compact_in_place", json.RawMessage(input), inputTokens), nil
		}

		if input, ok := strings.CutPrefix(inputText, "message_user: "); ok {
			return s.makeToolResponse("message_user", json.RawMessage(input), inputTokens), nil
		}

		for _, tool := range []string{"send_to_thread", "send_to_channel", "add_reaction"} {
			if input, ok := strings.CutPrefix(inputText, tool+": "); ok {
				return s.makeToolResponse(tool, json.RawMessage(input), inputTokens), nil
			}
		}

		if path, ok := strings.CutPrefix(inputText, "change_dir: "); ok {
			return s.makeChangeDirToolResponse(path, inputTokens), nil
		}

		if path, ok := strings.CutPrefix(inputText, "read_image: "); ok {
			return s.makeReadImageToolResponse(strings.TrimSpace(path), inputTokens), nil
		}

		if delayStr, ok := strings.CutPrefix(inputText, "delay: "); ok {
			delaySeconds, err := strconv.ParseFloat(delayStr, 64)
			if err == nil && delaySeconds > 0 {
				delayDuration := time.Duration(delaySeconds * float64(time.Second))
				select {
				case <-time.After(delayDuration):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return s.makeResponse(fmt.Sprintf("Delayed for %s seconds", delayStr), inputTokens), nil
		}

		// An input mentioning this sentinel anywhere (e.g. embedded in a
		// summarization transcript) yields an empty-text response, used to test
		// handling of models that return no content (e.g. refusals).
		if strings.Contains(inputText, "PREDICTABLE_EMPTY_RESPONSE") {
			return s.makeResponse("", inputTokens), nil
		}

		if strings.Contains(inputText, "<transcribing_audio_skill>") {
			return s.makeResponse("predictable spoken words", inputTokens), nil
		}

		// Default response for undefined inputs
		return s.makeResponse("edit predictable.go to add a response for that one...", inputTokens), nil
	}
}

// makeMaxTokensResponse creates a response that simulates hitting max_tokens limit
func (s *Service) makeMaxTokensResponse(text string, inputTokens uint64) *llm.Response {
	outputTokens := uint64(len(text) / 4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: text},
		},
		StopReason: llm.StopReasonMaxTokens,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeRefusalResponse creates a response that simulates the model declining to
// continue (stop_reason=refusal). Mirrors what real providers do: they may emit
// only a thinking block (or nothing) and set stop_reason=refusal, leaving no
// visible content for the user.
func (s *Service) makeRefusalResponse(inputTokens uint64) *llm.Response {
	return &llm.Response{
		ID:    fmt.Sprintf("pred-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeThinking, Thinking: "", Signature: "pred-sig"},
		},
		StopReason: llm.StopReasonRefusal,
		RefusalDetails: &llm.RefusalDetails{
			Category: "cyber",
			Explanation: "This request triggered restrictions on violative cyber " +
				"content and was blocked under Anthropic's Usage Policy. To learn " +
				"more, see https://platform.claude.com/docs/en/build-with-claude/refusals-and-fallback.",
		},
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: 42,
		},
	}
}

// A "stream: " reply takes streamTotal whatever its length, a piece every
// streamEvery: long enough for a client to see it grow.
const (
	streamTotal = 300 * time.Millisecond
	streamEvery = 75 * time.Millisecond
)

// timedStream reads "stream <total>/<every>: <text>".
func timedStream(input string) (total, every time.Duration, text string, ok bool) {
	spec, text, found := strings.Cut(input, ": ")
	spec, isStream := strings.CutPrefix(spec, "stream ")
	if !found || !isStream {
		return 0, 0, "", false
	}
	totalSpec, everySpec, found := strings.Cut(spec, "/")
	total, err1 := time.ParseDuration(totalSpec)
	every, err2 := time.ParseDuration(everySpec)
	if !found || err1 != nil || err2 != nil || every <= 0 || total <= 0 {
		return 0, 0, "", false
	}
	return total, every, text, true
}

// streamText sends text through req.OnStream over total, as a streaming
// provider adapter does before it returns the reply: every <every>, and at
// total, the characters due by then. Cancelled part way, it returns the
// context's error.
func streamText(ctx context.Context, req *llm.Request, text string, total, every time.Duration) error {
	if req.OnStream == nil {
		return nil
	}
	runes := []rune(text)
	sent := 0
	for elapsed := time.Duration(0); sent < len(runes); {
		tick := min(elapsed+every, total)
		select {
		case <-time.After(tick - elapsed):
		case <-ctx.Done():
			return ctx.Err()
		}
		elapsed = tick
		if due := len(runes) * int(elapsed) / int(total); due > sent {
			req.OnStream(llm.StreamDelta{Type: "text", Text: string(runes[sent:due])})
			sent = due
		}
	}
	return nil
}

// Gates of "stream until <gate>: " replies, by name, in this process. A
// gate is open once a request says "release: <gate>", before or after a
// reply waits on it, and is gone once no reply waits on it any more.
var gates struct {
	sync.Mutex
	byName map[string]*gateState
}

type gateState struct {
	open    chan struct{}
	waiters int
}

// gate returns name's gate, made if need be. Call it with gates locked.
func gate(name string) *gateState {
	if gates.byName == nil {
		gates.byName = map[string]*gateState{}
	}
	g := gates.byName[name]
	if g == nil {
		g = &gateState{open: make(chan struct{})}
		gates.byName[name] = g
	}
	return g
}

func release(name string) {
	gates.Lock()
	defer gates.Unlock()
	g := gate(name)
	select {
	case <-g.open:
	default:
		close(g.open)
	}
}

// awaitGate returns once name's gate is open, or with the context's error.
func awaitGate(ctx context.Context, name string) error {
	gates.Lock()
	g := gate(name)
	g.waiters++
	gates.Unlock()
	defer func() {
		gates.Lock()
		defer gates.Unlock()
		if g.waiters--; g.waiters == 0 {
			delete(gates.byName, name)
		}
	}()
	select {
	case <-g.open:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// streamGated sends the first half of text through req.OnStream, then,
// once the gate is open, the rest. Cancelled while it waits, it returns
// the context's error. Without req.OnStream there's no part way to show,
// so it returns at once, as a "stream: " reply does.
func streamGated(ctx context.Context, req *llm.Request, text, name string) error {
	if req.OnStream == nil {
		return nil
	}
	runes := []rune(text)
	half := len(runes) / 2
	req.OnStream(llm.StreamDelta{Type: "text", Text: string(runes[:half])})
	if err := awaitGate(ctx, name); err != nil {
		return err
	}
	req.OnStream(llm.StreamDelta{Type: "text", Text: string(runes[half:])})
	return nil
}

// makeResponse creates a simple text response
func (s *Service) makeResponse(text string, inputTokens uint64) *llm.Response {
	outputTokens := uint64(len(text) / 4) // ~4 chars per token
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: text},
		},
		StopReason: llm.StopReasonStopSequence,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeBashToolResponse creates a response that calls the bash tool
func (s *Service) makeBashToolResponse(command string, background bool, sshTarget *string, cwd string, inputTokens uint64) *llm.Response {
	// Properly marshal the command to avoid JSON escaping issues
	toolInputData := map[string]any{"command": command}
	if cwd != "" {
		toolInputData["cwd"] = cwd
	}
	if background {
		toolInputData["background"] = true
	}
	if sshTarget != nil {
		toolInputData["ssh_target"] = *sshTarget
	}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := fmt.Sprintf("I'll run the command: %s", command)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-bash-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        "tool_bash_" + rand.Text(),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "bash",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeThinkingResponse creates a response with extended thinking content
func (s *Service) makeThinkingResponse(thoughts string, inputTokens uint64) *llm.Response {
	responseText := "I've considered my approach."
	outputTokens := uint64(len(responseText)/4 + len(thoughts)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-thinking-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeThinking, Thinking: thoughts},
			{Type: llm.ContentTypeText, Text: responseText},
		},
		StopReason: llm.StopReasonEndTurn,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makePatchToolResponse creates a response that calls the patch tool
func (s *Service) makePatchToolResponse(filePath string, inputTokens uint64) *llm.Response {
	// Properly marshal the patch data to avoid JSON escaping issues
	toolInputData := map[string]any{
		"path": filePath,
		"patches": []map[string]string{{
			"operation": "replace", "oldText": "example", "newText": "updated example",
		}},
	}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := fmt.Sprintf("I'll patch the file: %s", filePath)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-patch-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "patch",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makePatchToolResponseOverwrite creates a response that uses overwrite operation (always succeeds)
func (s *Service) makePatchToolResponseOverwrite(filePath string, inputTokens uint64) *llm.Response {
	toolInputData := map[string]any{
		"path": filePath,
		"patches": []map[string]string{{
			"operation": "overwrite", "newText": "This is the new content of the file.\nLine 2\nLine 3\n",
		}},
	}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := fmt.Sprintf("I'll create/overwrite the file: %s", filePath)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-patch-overwrite-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "patch",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeBigPatchToolResponse overwrites a fresh file with a few hundred lines of
// code, so the resulting unified diff renders as an @pierre/diffs view many
// viewports tall. The path is unique per call so repeated turns each produce a
// full-file diff rather than a no-op.
func (s *Service) makeBigPatchToolResponse(inputTokens uint64) *llm.Response {
	var body strings.Builder
	body.WriteString("package big\n\n")
	for i := range 200 {
		fmt.Fprintf(&body, "// line %d of a deliberately tall generated file\nfunc Fn%d() int { return %d }\n\n", i, i, i)
	}
	filePath := fmt.Sprintf("/tmp/shelley-big-patch-%d.go", time.Now().UnixNano())
	toolInputData := map[string]any{
		"path": filePath,
		"patches": []map[string]string{{
			"operation": "overwrite", "newText": body.String(),
		}},
	}
	toolInputBytes, err := json.Marshal(toolInputData)
	if err != nil {
		panic(err)
	}
	responseText := fmt.Sprintf("I'll write a large file: %s", filePath)
	return &llm.Response{
		ID:    fmt.Sprintf("pred-big-patch-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "patch",
				ToolInput: json.RawMessage(toolInputBytes),
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: uint64(len(responseText)/4 + len(toolInputBytes)/4),
		},
	}
}

// makeMalformedPatchToolResponse creates a response with malformed JSON that will fail to parse
// This simulates when Anthropic sends back invalid JSON in the tool input
func (s *Service) makeMalformedPatchToolResponse(inputTokens uint64) *llm.Response {
	// This malformed JSON has a string where an object is expected (patch field)
	// Mimics the error: "cannot unmarshal string into Go struct field PatchInputOneSingular.patch"
	malformedJSON := `{"path":"/home/agent/example.css","patch":"<parameter name=\"operation\">replace","oldText":".example {\n  color: red;\n}","newText":".example {\n  color: blue;\n}"}`
	toolInput := json.RawMessage(malformedJSON)
	return &llm.Response{
		ID:    fmt.Sprintf("pred-patch-malformed-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "I'll patch the file with the changes."},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "patch",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: 50,
		},
	}
}

// makeStringifiedPatchToolResponse creates a patch call whose patches member
// is a JSON string holding the array, which llm.CoerceToolInput unwraps.
func (s *Service) makeStringifiedPatchToolResponse(inputTokens uint64) *llm.Response {
	patches, err := json.Marshal(`[{"operation":"overwrite","newText":"hello from a stringified patch\n"}]`)
	if err != nil {
		panic(err)
	}
	resp := s.makeMalformedPatchToolResponse(inputTokens)
	resp.ID = fmt.Sprintf("pred-patch-stringified-%d", time.Now().UnixNano())
	resp.Content[1].ToolInput = json.RawMessage(`{"path":"/tmp/test-patch-stringified.txt","patches":` + string(patches) + `}`)
	return resp
}

// GetRecentRequests returns the recent requests made to this service
func (s *Service) GetRecentRequests() []*llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.recentRequests) == 0 {
		return nil
	}

	requests := make([]*llm.Request, len(s.recentRequests))
	copy(requests, s.recentRequests)
	return requests
}

// GetLastRequest returns the most recent request, or nil if none
func (s *Service) GetLastRequest() *llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.recentRequests) == 0 {
		return nil
	}
	return s.recentRequests[len(s.recentRequests)-1]
}

// SetResponseDelay makes every Do() call block for d before responding,
// so tests can keep a conversation "working" for a deterministic window.
func (s *Service) SetResponseDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.responseDelay = d
}

// ClearRequests clears the request history
func (s *Service) ClearRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.recentRequests = nil
}

// countRequestTokens estimates token count based on character count.
// Uses a simple ~4 chars per token approximation.
func (s *Service) countRequestTokens(req *llm.Request) uint64 {
	var totalChars int

	// Count system prompt characters
	for _, sys := range req.System {
		totalChars += len(sys.Text)
	}

	// Count message characters
	for _, msg := range req.Messages {
		for _, content := range msg.Content {
			switch content.Type {
			case llm.ContentTypeText:
				totalChars += len(content.Text)
			case llm.ContentTypeToolUse:
				totalChars += len(content.ToolName)
				totalChars += len(content.ToolInput)
			case llm.ContentTypeToolResult:
				for _, result := range content.ToolResult {
					if result.Type == llm.ContentTypeText {
						totalChars += len(result.Text)
					}
				}
			}
		}
	}

	// Count tool definitions
	for _, tool := range req.Tools {
		totalChars += len(tool.Name)
		totalChars += len(tool.Description)
		totalChars += len(tool.InputSchema)
	}

	// ~4 chars per token is a rough approximation
	return uint64(totalChars / 4)
}

// makeScreenshotToolResponse creates a response that calls the screenshot tool
func (s *Service) makeScreenshotToolResponse(selector string, inputTokens uint64) *llm.Response {
	// The browser tool dispatches on "action"; without it the call fails with
	// `unknown action: ""`.
	toolInputData := map[string]any{"action": "screenshot"}
	if selector != "" {
		toolInputData["selector"] = selector
	}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := "Taking a screenshot..."
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-screenshot-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "browser",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeReadImageToolResponse creates a response that calls the read_image tool
func (s *Service) makeReadImageToolResponse(path string, inputTokens uint64) *llm.Response {
	toolInputBytes, _ := json.Marshal(map[string]string{"path": path})
	responseText := fmt.Sprintf("Reading %s...", path)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-read_image-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "read_image",
				ToolInput: json.RawMessage(toolInputBytes),
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// makeToolResponse calls tool with input verbatim.
func (s *Service) makeToolResponse(tool string, input json.RawMessage, inputTokens uint64) *llm.Response {
	nano := time.Now().UnixNano()
	return &llm.Response{
		ID:    fmt.Sprintf("pred-%s-%d", tool, nano),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{{
			ID:        fmt.Sprintf("tool_%s_%d", tool, nano),
			Type:      llm.ContentTypeToolUse,
			ToolName:  tool,
			ToolInput: input,
		}},
		StopReason: llm.StopReasonToolUse,
		Usage:      llm.Usage{InputTokens: inputTokens, OutputTokens: uint64(len(input)/4 + 1)},
	}
}

// makeChangeDirToolResponse creates a response that calls the change_dir tool
func (s *Service) makeChangeDirToolResponse(path string, inputTokens uint64) *llm.Response {
	toolInputData := map[string]string{"path": path}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := fmt.Sprintf("I'll change to directory: %s", path)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-change_dir-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "change_dir",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

func (s *Service) makeMessageParentToolResponse(text string, endTurn bool, inputTokens uint64) *llm.Response {
	toolInput, _ := json.Marshal(map[string]any{"text": text, "end_turn": endTurn})
	return &llm.Response{
		ID:    fmt.Sprintf("pred-message_parent-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{{
			ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
			Type:      llm.ContentTypeToolUse,
			ToolName:  "message_parent",
			ToolInput: toolInput,
		}},
		StopReason: llm.StopReasonToolUse,
		Usage:      llm.Usage{InputTokens: inputTokens, OutputTokens: uint64(len(toolInput)/4 + 1)},
	}
}

func (s *Service) makeSubagentToolResponse(slug, prompt string, inputTokens uint64) *llm.Response {
	toolInputData := map[string]any{
		"slug":   slug,
		"prompt": prompt,
	}
	toolInputBytes, _ := json.Marshal(toolInputData)
	toolInput := json.RawMessage(toolInputBytes)
	responseText := fmt.Sprintf("Delegating to subagent '%s'...", slug)
	outputTokens := uint64(len(responseText)/4 + len(toolInputBytes)/4)
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:    fmt.Sprintf("pred-subagent-%d", time.Now().UnixNano()),
		Type:  "message",
		Role:  llm.MessageRoleAssistant,
		Model: "predictable-v1",
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: responseText},
			{
				ID:        fmt.Sprintf("tool_%d", time.Now().UnixNano()%1000),
				Type:      llm.ContentTypeToolUse,
				ToolName:  "subagent",
				ToolInput: toolInput,
			},
		},
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

// webCite builds an Anthropic-shaped citation array for a single source.
func webCite(citedText, url, title string) json.RawMessage {
	b, _ := json.Marshal([]map[string]string{{
		"type":            "web_search_result_location",
		"cited_text":      citedText,
		"url":             url,
		"title":           title,
		"encrypted_index": "idx",
	}})
	return json.RawMessage(b)
}

// makeWebSearchCitationsResponse reproduces the multi-block message Anthropic
// returns for a server-side web search: a server_tool_use block, the
// web_search_tool_result with sources, then a long run of short text blocks
// where cited quotes carry a Citations array. The UI should coalesce the
// adjacent text blocks into flowing paragraphs and surface inline citation
// markers + a Sources list.
func (s *Service) makeWebSearchCitationsResponse(inputTokens uint64) *llm.Response {
	baseNano := time.Now().UnixNano()
	searchID := fmt.Sprintf("srvtoolu_%d", baseNano%100000)

	searchInput, _ := json.Marshal(map[string]string{"query": "pi coding agent switch models"})

	const (
		urlGit   = "https://github.com/earendil-works/pi"
		urlDocs  = "https://pi.dev/docs/models"
		urlBlog  = "https://pi.dev/blog/model-switching"
		titleGit = "earendil-works/pi: a tiny coding agent"
		titleDoc = "Pi Docs — Switching models mid-session"
		titleBlg = "Model switching workflows with Pi"
	)

	content := []llm.Content{
		{
			ID:        searchID,
			Type:      llm.ContentTypeServerToolUse,
			ToolName:  "web_search",
			ToolInput: json.RawMessage(searchInput),
		},
		{
			Type:      llm.ContentTypeWebSearchToolResult,
			ToolUseID: searchID,
			ToolResult: []llm.Content{
				{Type: llm.ContentTypeWebSearchResult, Title: titleGit, URL: urlGit, PageAge: "3 days ago"},
				{Type: llm.ContentTypeWebSearchResult, Title: titleDoc, URL: urlDocs, PageAge: "1 week ago"},
				{Type: llm.ContentTypeWebSearchResult, Title: titleBlg, URL: urlBlog, PageAge: "2 months ago"},
			},
		},
		// Now the prose, split into many small text blocks the way Anthropic
		// streams it: a sentence is interrupted by a cited quote in its own block.
		{Type: llm.ContentTypeText, Text: "Pi makes mid-session model switching a core feature, so you can change models on an in-progress conversation without losing context.\n\n**Built-in ways to switch:**\n- "},
		{Type: llm.ContentTypeText, Text: "Switch models mid-session with /model or Ctrl+L. Cycle through your favorites with Ctrl+P.", Citations: webCite("Switch models mid-session with /model or Ctrl+L", urlDocs, titleDoc)},
		{Type: llm.ContentTypeText, Text: " The `/model` command is the discoverable way if you don't want to remember the shortcut.\n\n**Why this is seamless:** Pi sits on a unified multi-provider API layer, so "},
		{Type: llm.ContentTypeText, Text: "mid-session model switching across 15+ providers lets you use Claude for exploration, GPT for a second opinion, Gemini for large context.", Citations: webCite("mid-session model switching across 15+ providers", urlGit, titleGit)},
		{Type: llm.ContentTypeText, Text: "\n\n**Typical workflow people use:**\n"},
		{Type: llm.ContentTypeText, Text: "Start with a small model for quick lookups and small edits, switch to a larger model for complex reasoning and multi-file changes, then switch back to the small one for running tests and fixing lint errors.", Citations: webCite("Start with a small model for quick lookups", urlBlog, titleBlg)},
		{Type: llm.ContentTypeText, Text: "\n\nOne nice bonus tied to switching: Pi keeps "},
		{Type: llm.ContentTypeText, Text: "tree-structured sessions — every branch preserved; rewind 10 messages, try something else, never lose work", Citations: webCite("tree-structured sessions — every branch preserved", urlGit, titleGit)},
		{Type: llm.ContentTypeText, Text: ", so model switching pairs well with rewinding to retry a step with a different model."},
	}

	outputTokens := uint64(0)
	for _, c := range content {
		outputTokens += uint64(len(c.Text) / 4)
	}
	if outputTokens == 0 {
		outputTokens = 1
	}
	return &llm.Response{
		ID:         fmt.Sprintf("pred-websearch-%d", baseNano),
		Type:       "message",
		Role:       llm.MessageRoleAssistant,
		Model:      "predictable-v1",
		Content:    content,
		StopReason: llm.StopReasonStopSequence,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: outputTokens,
		},
	}
}

func (s *Service) makeWebSearchWithoutResultsResponse(inputTokens uint64) *llm.Response {
	resp := s.makeWebSearchCitationsResponse(inputTokens)
	content := resp.Content[:0]
	for _, block := range resp.Content {
		if block.Type != llm.ContentTypeWebSearchToolResult {
			content = append(content, block)
		}
	}
	resp.Content = content
	return resp
}

// makeToolSmorgasbordResponse creates a response that uses all available tool types
func (s *Service) makeToolSmorgasbordResponse(inputTokens uint64) *llm.Response {
	baseNano := time.Now().UnixNano()
	content := []llm.Content{
		{Type: llm.ContentTypeText, Text: "Here's a sample of all the tools:"},
	}

	// bash tool
	bashInput, _ := json.Marshal(map[string]string{"command": "echo 'hello from bash'", "cwd": "."})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_bash_%d", baseNano%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "bash",
		ToolInput: json.RawMessage(bashInput),
	})

	content = append(content, llm.Content{ID: "demo-read-code", Type: llm.ContentTypeToolUse, ToolName: "read_code", ToolInput: json.RawMessage(`{"searches":[{"query":"readCodeName","path":"claudetool/read_code.go","context":2}],"reads":[{"path":"go.mod","from":1,"to":5}]}`)})

	// extended thinking content (not a tool)
	content = append(content, llm.Content{
		Type:     llm.ContentTypeThinking,
		Thinking: "I'm thinking about the best approach for this task. Let me consider all the options available.",
	})

	// patch tool
	patchInput, _ := json.Marshal(map[string]any{
		"path": "/tmp/example.txt",
		"patches": []map[string]string{{
			"operation": "replace", "oldText": "foo", "newText": "bar",
		}},
	})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_patch_%d", (baseNano+2)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "patch",
		ToolInput: json.RawMessage(patchInput),
	})

	// browser: screenshot action
	screenshotInput, _ := json.Marshal(map[string]string{"action": "screenshot"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_screenshot_%d", (baseNano+3)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(screenshotInput),
	})

	// browser: pdf action
	pdfInput, _ := json.Marshal(map[string]string{"action": "pdf"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_pdf_%d", (baseNano+4)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(pdfInput),
	})

	// browser: navigate action
	navigateInput, _ := json.Marshal(map[string]string{
		"action":     "navigate",
		"url":        "https://example.com",
		"expression": "({url: location.href, title: document.title})",
	})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_navigate_%d", (baseNano+5)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(navigateInput),
	})

	// browser: eval action
	evalInput, _ := json.Marshal(map[string]string{"action": "eval", "expression": "document.title"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_eval_%d", (baseNano+6)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(evalInput),
	})

	// read_image tool (separate from browser)
	readImageInput, _ := json.Marshal(map[string]string{"path": "/tmp/image.png"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_readimg_%d", (baseNano+7)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "read_image",
		ToolInput: json.RawMessage(readImageInput),
	})

	// browser: console_logs action
	consoleInput, _ := json.Marshal(map[string]string{"action": "console_logs"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_console_%d", (baseNano+8)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(consoleInput),
	})

	// browser: emulate_device action (folded-in emulation family)
	emulateInput, _ := json.Marshal(map[string]string{"action": "emulate_device", "device": "iphone_14"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_emulate_%d", (baseNano+9)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(emulateInput),
	})

	// browser: emulate_color_scheme action
	colorSchemeInput, _ := json.Marshal(map[string]string{"action": "emulate_color_scheme", "color_scheme": "dark"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_color_scheme_%d", (baseNano+23)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(colorSchemeInput),
	})

	// browser: network_enable action (folded-in network family)
	networkInput, _ := json.Marshal(map[string]string{"action": "network_enable"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_network_%d", (baseNano+10)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(networkInput),
	})

	// browser: accessibility_tree action (folded-in accessibility family)
	accessibilityInput, _ := json.Marshal(map[string]string{"action": "accessibility_tree"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_a11y_%d", (baseNano+11)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(accessibilityInput),
	})

	// browser: profile_metrics action (folded-in profiling family)
	profileInput, _ := json.Marshal(map[string]string{"action": "profile_metrics"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_profile_%d", (baseNano+12)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(profileInput),
	})

	// Backwards-compat: old standalone browser_* tool names from existing DBs.
	// These must still render with their specialized components.
	oldEmulateInput, _ := json.Marshal(map[string]string{"action": "device", "device": "ipad"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_old_emulate_%d", (baseNano+16)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser_emulate",
		ToolInput: json.RawMessage(oldEmulateInput),
	})
	oldNetworkInput, _ := json.Marshal(map[string]string{"action": "enable"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_old_network_%d", (baseNano+17)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser_network",
		ToolInput: json.RawMessage(oldNetworkInput),
	})
	oldA11yInput, _ := json.Marshal(map[string]string{"action": "tree"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_old_a11y_%d", (baseNano+18)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser_accessibility",
		ToolInput: json.RawMessage(oldA11yInput),
	})
	oldProfileInput, _ := json.Marshal(map[string]string{"action": "metrics"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_old_profile_%d", (baseNano+19)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser_profile",
		ToolInput: json.RawMessage(oldProfileInput),
	})

	// llm_one_shot tool
	llmInput, _ := json.Marshal(map[string]any{"prompt_files": []string{"/tmp/test-prompt.txt", "/tmp/test-image.png"}})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_llm_%d", (baseNano+13)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "llm_one_shot",
		ToolInput: json.RawMessage(llmInput),
	})

	// compact_in_place tool
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_compact_%d", (baseNano+15)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "compact_in_place",
		ToolInput: json.RawMessage(`{"action":"index"}`),
	})

	// message_user tool (a reply to the smorgasbord request, with a reaction)
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_message_user_%d", (baseNano+20)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "message_user",
		ToolInput: json.RawMessage(`{"text":"On it: **building** now.","format":"markdown","reply_to":2,"reaction":"👍"}`),
	})

	// Slack tools
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_send_to_thread_%d", (baseNano+21)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "send_to_thread",
		ToolInput: json.RawMessage(`{"channel":"C0123","thread_ts":"1700000000.000100","text":"On it.","files":["report.txt"]}`),
	})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_add_reaction_%d", (baseNano+22)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "add_reaction",
		ToolInput: json.RawMessage(`{"channel":"C0123","ts":"1700000000.000100","emoji":"eyes"}`),
	})

	// browser: screencast_stop action (tests screencast UI widget)
	screencastInput, _ := json.Marshal(map[string]string{"action": "screencast_stop"})
	content = append(content, llm.Content{
		ID:        fmt.Sprintf("tool_screencast_%d", (baseNano+14)%1000),
		Type:      llm.ContentTypeToolUse,
		ToolName:  "browser",
		ToolInput: json.RawMessage(screencastInput),
	})

	return &llm.Response{
		ID:         fmt.Sprintf("pred-smorgasbord-%d", baseNano),
		Type:       "message",
		Role:       llm.MessageRoleAssistant,
		Model:      "predictable-v1",
		Content:    content,
		StopReason: llm.StopReasonToolUse,
		Usage: llm.Usage{
			InputTokens:  inputTokens,
			OutputTokens: 200,
		},
	}
}

const wideTablesMarkdown = `Here are some wide tables to test rendering:

## Narrow Table (should look fine)

| Name | Age | City |
|------|-----|------|
| Alice | 30 | NYC |
| Bob | 25 | LA |

## Wide Table (many columns)

| ID | First Name | Last Name | Email Address | Phone Number | Street Address | City | State | Zip Code | Country | Department | Job Title | Start Date | Salary | Manager |
|----|-----------|-----------|--------------|-------------|---------------|------|-------|----------|---------|-----------|-----------|-----------|--------|--------|
| 1 | Alexander | Montgomery | alexander.montgomery@longcompanyname.com | +1-555-0123 | 1234 Willowbrook Lane | San Francisco | California | 94102 | United States | Engineering | Senior Staff Engineer | 2019-03-15 | $185,000 | Sarah Johnson |
| 2 | Elizabeth | Fitzgerald | elizabeth.fitzgerald@longcompanyname.com | +1-555-0456 | 5678 Meadowridge Drive | New York | New York | 10001 | United States | Product Management | Director of Product | 2018-07-22 | $210,000 | Michael Chen |
| 3 | Christopher | Worthington | christopher.worthington@longcompanyname.com | +1-555-0789 | 9012 Thunderbird Road | Chicago | Illinois | 60601 | United States | Data Science | Principal Data Scientist | 2020-01-10 | $195,000 | Sarah Johnson |

## Table with Code and Long Content

| Function | Signature | Description | Example Usage | Return Type |
|----------|-----------|-------------|---------------|-------------|
| ` + "`processDataPipeline`" + ` | ` + "`func processDataPipeline(ctx context.Context, input []DataRecord, opts ...ProcessOption) (*PipelineResult, error)`" + ` | Processes a batch of data records through the configured pipeline stages | ` + "`result, err := processDataPipeline(ctx, records, WithParallelism(4), WithTimeout(30*time.Second))`" + ` | ` + "`*PipelineResult`" + ` |
| ` + "`validateConfiguration`" + ` | ` + "`func validateConfiguration(cfg *Config, validators ...ConfigValidator) ([]ValidationError, error)`" + ` | Validates the configuration against all registered validators | ` + "`errs, err := validateConfiguration(cfg, RequiredFieldsValidator{}, RangeValidator{})`" + ` | ` + "`[]ValidationError`" + ` |

## Table with Long Headers

| Configuration Parameter Name | Default Value | Minimum Allowed Value | Maximum Allowed Value | Environment Variable Override | Description of Behavior |
|------------------------------|---------------|----------------------|----------------------|------------------------------|-------------------------|
| max_concurrent_connections | 100 | 1 | 10000 | APP_MAX_CONNECTIONS | Limits simultaneous connections |
| request_timeout_seconds | 30 | 1 | 300 | APP_REQUEST_TIMEOUT | Per-request timeout |
| background_worker_pool_size | 4 | 1 | 64 | APP_WORKER_POOL | Number of background workers |

## Numeric Data Table

| Metric | Q1 2024 | Q2 2024 | Q3 2024 | Q4 2024 | YoY Change | Trend |
|--------|---------|---------|---------|---------|------------|-------|
| Revenue ($M) | 12.45 | 13.82 | 15.01 | 16.73 | +34.4% | 📈 |
| Active Users | 1,234,567 | 1,456,789 | 1,678,901 | 1,890,123 | +53.2% | 📈 |
| Churn Rate | 4.2% | 3.8% | 3.5% | 3.1% | -26.2% | 📉 |
| NPS Score | 42 | 45 | 48 | 52 | +23.8% | 📈 |

That's a variety of table widths for testing!`

// makeTurnEndResponse answers the fields the turn-end prompt asks for.
//
// It suggests asking for more about the reply the request follows, as an
// echo so that sending it works too. A reply of "no suggestion" gets none. A
// reply whose last line is "Quick replies: a,b" offers those, split at commas
// but otherwise verbatim so tests can try what the server keeps; otherwise,
// one ending in "?" offers "Yes" and "No".
//
// Its vocabulary is the pairs on the user's lines "Vocabulary: heard=meant,…".
//
// It judges the conversation to await the user unless the reply says
// "(still working)". It gives no verdict on a reply that says "(no verdict)",
// and none the first time it is asked about one that says "(no verdict at
// first)". "Input needed: " and "Handoff: " specify requests. "Waiting on: "
// lists comma-separated dependencies. "(finished)" offers archive.
//
// It renames the conversation as the user's latest line "Rename: name | reason"
// says, if any.
func (s *Service) makeTurnEndResponse(req *llm.Request, prompt string, inputTokens uint64) *llm.Response {
	var reply string
	if n := len(req.Messages); n >= 2 {
		for _, c := range req.Messages[n-2].Content {
			if c.Type == llm.ContentTypeText {
				reply = c.Text
			}
		}
	}
	answer := map[string]any{}
	if strings.Contains(prompt, `"awaiting_user":`) && s.hasVerdict(reply) {
		answer["awaiting_user"] = !strings.Contains(reply, "(still working)")
		if strings.Contains(reply, "(finished)") {
			answer["archive_reason"] = "verified_delivery"
		}
		for line := range strings.Lines(reply) {
			if action, ok := strings.CutPrefix(strings.TrimSpace(line), "Input needed: "); ok {
				answer["input_kind"], answer["input_action"] = "blocked", action
			}
			if action, ok := strings.CutPrefix(strings.TrimSpace(line), "Handoff: "); ok {
				answer["input_kind"], answer["input_action"] = "handoff", action
			}
			if waits, ok := strings.CutPrefix(strings.TrimSpace(line), "Waiting on: "); ok {
				answer["waiting_on"] = strings.Split(waits, ",")
			}
		}
	}
	if strings.Contains(prompt, `"vocabulary":`) {
		vocabulary := []map[string]string{}
		for _, m := range req.Messages[:len(req.Messages)-1] {
			for _, c := range m.Content {
				if m.Role != llm.MessageRoleUser || c.Type != llm.ContentTypeText {
					continue
				}
				for line := range strings.Lines(c.Text) {
					if list, ok := strings.CutPrefix(strings.TrimSpace(line), "Vocabulary: "); ok {
						for pair := range strings.SplitSeq(list, ",") {
							heard, meant, _ := strings.Cut(pair, "=")
							vocabulary = append(vocabulary, map[string]string{"heard": heard, "meant": meant})
						}
					}
				}
			}
		}
		answer["vocabulary"] = vocabulary
	}
	if strings.Contains(prompt, `"rename":`) {
		answer["rename"] = nil
		for _, m := range req.Messages[:len(req.Messages)-1] {
			for _, c := range m.Content {
				if m.Role != llm.MessageRoleUser || c.Type != llm.ContentTypeText {
					continue
				}
				for line := range strings.Lines(c.Text) {
					if rename, ok := strings.CutPrefix(strings.TrimSpace(line), "Rename: "); ok {
						name, reason, _ := strings.Cut(rename, " | ")
						answer["rename"] = map[string]string{"name": name, "reason": reason}
					}
				}
			}
		}
	}
	if !strings.Contains(prompt, `"suggestion":`) {
		text, _ := json.Marshal(answer)
		return s.makeResponse(string(text), inputTokens)
	}
	suggestion := any(nil)
	if reply != "no suggestion" {
		runes := []rune(strings.Join(strings.Fields(reply), " "))
		suggestion = "echo: More about " + string(runes[:min(len(runes), 100)])
	}
	quickReplies := []string{}
	lines := strings.Split(strings.TrimSpace(reply), "\n")
	if list, ok := strings.CutPrefix(lines[len(lines)-1], "Quick replies: "); ok {
		quickReplies = strings.Split(list, ",")
	} else if strings.HasSuffix(strings.TrimSpace(reply), "?") {
		quickReplies = []string{"Yes", "No"}
	}
	answer["suggestion"], answer["quick_replies"] = suggestion, quickReplies
	text, _ := json.Marshal(answer)
	return s.makeResponse(string(text), inputTokens)
}

// hasVerdict reports whether a turn-end request about reply gets a verdict.
func (s *Service) hasVerdict(reply string) bool {
	if !strings.Contains(reply, "(no verdict at first)") {
		return !strings.Contains(reply, "(no verdict)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := s.verdictAsked[reply]
	if s.verdictAsked == nil {
		s.verdictAsked = map[string]bool{}
	}
	s.verdictAsked[reply] = true
	return asked
}

// idleIndexRow matches the first row of a compact_in_place index.
var idleIndexRow = regexp.MustCompile("(?m)^id {2,}role.*\n(\\S+) ")

// idleNudgeFirstRow returns the first row id of the compact_in_place index in
// an idle compaction nudge ending req, which predictable answers by
// collapsing that row, or skips when the nudge says "Keep everything.".
func idleNudgeFirstRow(req *llm.Request) (string, bool) {
	if len(req.Messages) == 0 {
		return "", false
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != llm.MessageRoleUser || len(last.Content) != 2 ||
		!strings.HasPrefix(last.Content[0].Text, "[The conversation has been idle") {
		return "", false
	}
	m := idleIndexRow.FindStringSubmatch(last.Content[1].Text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// isAppContext reports whether c is a view's context the server appended to
// a user message (server.withAppContext).
func isAppContext(c llm.Content) bool {
	b, _ := json.Marshal(c.Display)
	var d struct{ Type string }
	return json.Unmarshal(b, &d) == nil && d.Type == "app_context"
}
