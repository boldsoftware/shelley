package oai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sashabaranov/go-openai"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/models/modelsdev"
)

func modelForTest(name string) Model {
	return Model{ModelName: name}
}

func TestToRoleFromString(t *testing.T) {
	tests := []struct {
		name     string
		role     string
		expected llm.MessageRole
	}{
		{
			name:     "assistant role",
			role:     "assistant",
			expected: llm.MessageRoleAssistant,
		},
		{
			name:     "user role",
			role:     "user",
			expected: llm.MessageRoleUser,
		},
		{
			name:     "tool role maps to assistant",
			role:     "tool",
			expected: llm.MessageRoleAssistant,
		},
		{
			name:     "system role maps to assistant",
			role:     "system",
			expected: llm.MessageRoleAssistant,
		},
		{
			name:     "function role maps to assistant",
			role:     "function",
			expected: llm.MessageRoleAssistant,
		},
		{
			name:     "unknown role defaults to user",
			role:     "unknown",
			expected: llm.MessageRoleUser,
		},
		{
			name:     "empty role defaults to user",
			role:     "",
			expected: llm.MessageRoleUser,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := toRoleFromString(tt.role)
			if result != tt.expected {
				t.Errorf("toRoleFromString(%q) = %v, expected %v", tt.role, result, tt.expected)
			}
		})
	}
}

func TestToStopReason(t *testing.T) {
	tests := []struct {
		name     string
		reason   string
		expected llm.StopReason
	}{
		{
			name:     "stop reason",
			reason:   "stop",
			expected: llm.StopReasonStopSequence,
		},
		{
			name:     "length reason",
			reason:   "length",
			expected: llm.StopReasonMaxTokens,
		},
		{
			name:     "tool_calls reason",
			reason:   "tool_calls",
			expected: llm.StopReasonToolUse,
		},
		{
			name:     "function_call reason",
			reason:   "function_call",
			expected: llm.StopReasonToolUse,
		},
		{
			name:     "content_filter reason",
			reason:   "content_filter",
			expected: llm.StopReasonStopSequence,
		},
		{
			name:     "unknown reason defaults to stop_sequence",
			reason:   "unknown",
			expected: llm.StopReasonStopSequence,
		},
		{
			name:     "empty reason defaults to stop_sequence",
			reason:   "",
			expected: llm.StopReasonStopSequence,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := toStopReason(tt.reason)
			if result != tt.expected {
				t.Errorf("toStopReason(%q) = %v, expected %v", tt.reason, result, tt.expected)
			}
		})
	}
}

func TestMaxImageDimension(t *testing.T) {
	// Test both Service and ResponsesService
	model := GPT41

	// Test Service.MaxImageDimension
	service := &Service{Model: model}
	result := service.MaxImageDimension()
	if result != 0 {
		t.Errorf("Service.MaxImageDimension() = %d, expected 0", result)
	}

	// Test ResponsesService.MaxImageDimension
	responsesService := &ResponsesService{Model: model}
	result2 := responsesService.MaxImageDimension()
	if result2 != 0 {
		t.Errorf("ResponsesService.MaxImageDimension() = %d, expected 0", result2)
	}
}

func TestConfigDetails(t *testing.T) {
	model := GPT41
	service := &Service{Model: model}

	details := service.ConfigDetails()

	expectedKeys := []string{"base_url", "model_name", "full_url", "api_key_env", "has_api_key_set"}
	for _, key := range expectedKeys {
		if _, exists := details[key]; !exists {
			t.Errorf("ConfigDetails() missing key: %s", key)
		}
	}

	if details["model_name"] != model.ModelName {
		t.Errorf("ConfigDetails()[model_name] = %s, expected %s", details["model_name"], model.ModelName)
	}

	if details["base_url"] != model.URL {
		t.Errorf("ConfigDetails()[base_url] = %s, expected %s", details["base_url"], model.URL)
	}

	if details["api_key_env"] != model.APIKeyEnv {
		t.Errorf("ConfigDetails()[api_key_env] = %s, expected %s", details["api_key_env"], model.APIKeyEnv)
	}
}

func TestOAIResponsesServiceConfigDetails(t *testing.T) {
	model := GPT41
	service := &ResponsesService{Model: model}

	details := service.ConfigDetails()

	expectedKeys := []string{"base_url", "model_name", "full_url", "api_key_env", "has_api_key_set"}
	for _, key := range expectedKeys {
		if _, exists := details[key]; !exists {
			t.Errorf("ConfigDetails() missing key: %s", key)
		}
	}

	// Check that the full_url is different (should be /responses instead of /chat/completions)
	if details["full_url"] != model.URL+"/responses" {
		t.Errorf("ConfigDetails()[full_url] = %s, expected %s", details["full_url"], model.URL+"/responses")
	}
}

func TestFromLLMContent(t *testing.T) {
	// Test text content
	textContent := llm.Content{
		Type: llm.ContentTypeText,
		Text: "Hello, world!",
	}
	text, toolCalls := fromLLMContent(textContent)
	if text != "Hello, world!" {
		t.Errorf("fromLLMContent(text) text = %q, expected %q", text, "Hello, world!")
	}
	if len(toolCalls) != 0 {
		t.Errorf("fromLLMContent(text) toolCalls length = %d, expected 0", len(toolCalls))
	}

	// Test tool use content
	toolUseContent := llm.Content{
		Type:      llm.ContentTypeToolUse,
		ID:        "tool-call-1",
		ToolName:  "get_weather",
		ToolInput: json.RawMessage(`{"location": "New York"}`),
	}
	text, toolCalls = fromLLMContent(toolUseContent)
	if text != "" {
		t.Errorf("fromLLMContent(toolUse) text = %q, expected empty string", text)
	}
	if len(toolCalls) != 1 {
		t.Errorf("fromLLMContent(toolUse) toolCalls length = %d, expected 1", len(toolCalls))
	} else {
		tc := toolCalls[0]
		if tc.Type != openai.ToolTypeFunction {
			t.Errorf("toolCall.Type = %q, expected %q", tc.Type, openai.ToolTypeFunction)
		}
		if tc.ID != "tool-call-1" {
			t.Errorf("toolCall.ID = %q, expected %q", tc.ID, "tool-call-1")
		}
		if tc.Function.Name != "get_weather" {
			t.Errorf("toolCall.Function.Name = %q, expected %q", tc.Function.Name, "get_weather")
		}
		if tc.Function.Arguments != `{"location": "New York"}` {
			t.Errorf("toolCall.Function.Arguments = %q, expected %q", tc.Function.Arguments, `{"location": "New York"}`)
		}
	}

	// Test tool result content
	toolResultContent := llm.Content{
		Type: llm.ContentTypeToolResult,
		ToolResult: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Sunny"},
			{Type: llm.ContentTypeText, Text: "72°F"},
		},
	}
	text, toolCalls = fromLLMContent(toolResultContent)
	expectedText := "Sunny\n72°F"
	if text != expectedText {
		t.Errorf("fromLLMContent(toolResult) text = %q, expected %q", text, expectedText)
	}
	if len(toolCalls) != 0 {
		t.Errorf("fromLLMContent(toolResult) toolCalls length = %d, expected 0", len(toolCalls))
	}

	// Thinking content is hoisted onto the outgoing message's reasoning_content
	// field by fromLLMMessage, so fromLLMContent itself returns no text and no
	// tool calls for thinking blocks.
	thinkingContent := llm.Content{
		Type:     llm.ContentTypeThinking,
		Thinking: "Thinking about the answer...",
	}
	text, toolCalls = fromLLMContent(thinkingContent)
	if text != "" {
		t.Errorf("fromLLMContent(thinking) text = %q, expected empty", text)
	}
	if len(toolCalls) != 0 {
		t.Errorf("fromLLMContent(thinking) toolCalls length = %d, expected 0", len(toolCalls))
	}
}

func TestToRawLLMContent(t *testing.T) {
	content := toRawLLMContent("test text")
	if content.Type != llm.ContentTypeText {
		t.Errorf("toRawLLMContent().Type = %v, expected %v", content.Type, llm.ContentTypeText)
	}
	if content.Text != "test text" {
		t.Errorf("toRawLLMContent().Text = %q, expected %q", content.Text, "test text")
	}
}

func TestToToolCallLLMContent(t *testing.T) {
	// Test with ID
	toolCall := openai.ToolCall{
		ID:   "tool-call-1",
		Type: openai.ToolTypeFunction,
		Function: openai.FunctionCall{
			Name:      "get_weather",
			Arguments: `{"location": "New York"}`,
		},
	}
	content := toToolCallLLMContent(toolCall)
	if content.Type != llm.ContentTypeToolUse {
		t.Errorf("toToolCallLLMContent().Type = %v, expected %v", content.Type, llm.ContentTypeToolUse)
	}
	if content.ID != "tool-call-1" {
		t.Errorf("toToolCallLLMContent().ID = %q, expected %q", content.ID, "tool-call-1")
	}
	if content.ToolName != "get_weather" {
		t.Errorf("toToolCallLLMContent().ToolName = %q, expected %q", content.ToolName, "get_weather")
	}
	if string(content.ToolInput) != `{"location": "New York"}` {
		t.Errorf("toToolCallLLMContent().ToolInput = %q, expected %q", string(content.ToolInput), `{"location": "New York"}`)
	}

	// Without an id it stays empty; the loop fills it in.
	toolCallNoID := openai.ToolCall{
		Type: openai.ToolTypeFunction,
		Function: openai.FunctionCall{
			Name:      "get_weather",
			Arguments: `{"location": "New York"}`,
		},
	}
	if id := toToolCallLLMContent(toolCallNoID).ID; id != "" {
		t.Errorf("toToolCallLLMContent() with no ID = %q, want empty", id)
	}
}

func TestToolArgumentsInput(t *testing.T) {
	for _, tt := range []struct {
		name, arguments, want string
	}{
		{"empty", "", `{}`},
		{"truncated", `{"command": "ls`, `"{\"command\": \"ls"`},
		{"trailing garbage", `{"a":1} trailing`, `"{\"a\":1} trailing"`},
		{"quoted object", `"{\"a\":1}"`, `"{\"a\":1}"`},
		{"null", `null`, `null`},
		{"array", `[]`, `[]`},
		{"valid", `{"a":1}`, `{"a":1}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			input := toolArgumentsInput(tt.arguments)
			if string(input) != tt.want {
				t.Fatalf("toolArgumentsInput = %q, want %q", input, tt.want)
			}
			content := llm.Content{ID: "call_1", Type: llm.ContentTypeToolUse, ToolName: "bash", ToolInput: input}
			message := llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{content}}
			if _, err := json.Marshal(message); err != nil {
				t.Fatalf("marshal assistant tool-use message: %v", err)
			}
		})
	}
}

func TestToToolResultLLMContent(t *testing.T) {
	msg := openai.ChatCompletionMessage{
		Role:       "tool",
		Content:    "Sunny weather",
		ToolCallID: "tool-call-1",
	}
	content := toToolResultLLMContent(msg)
	if content.Type != llm.ContentTypeToolResult {
		t.Errorf("toToolResultLLMContent().Type = %v, expected %v", content.Type, llm.ContentTypeToolResult)
	}
	if content.ToolUseID != "tool-call-1" {
		t.Errorf("toToolResultLLMContent().ToolUseID = %q, expected %q", content.ToolUseID, "tool-call-1")
	}
	if len(content.ToolResult) != 1 {
		t.Errorf("toToolResultLLMContent().ToolResult length = %d, expected 1", len(content.ToolResult))
	} else {
		result := content.ToolResult[0]
		if result.Type != llm.ContentTypeText {
			t.Errorf("ToolResult[0].Type = %v, expected %v", result.Type, llm.ContentTypeText)
		}
		if result.Text != "Sunny weather" {
			t.Errorf("ToolResult[0].Text = %q, expected %q", result.Text, "Sunny weather")
		}
	}
	if content.ToolError != false {
		t.Errorf("toToolResultLLMContent().ToolError = %v, expected false", content.ToolError)
	}
}

func TestToLLMContents(t *testing.T) {
	// Test tool response message
	toolMsg := openai.ChatCompletionMessage{
		Role:       "tool",
		Content:    "Sunny weather",
		ToolCallID: "tool-call-1",
	}
	contents := toLLMContents(toolMsg)
	if len(contents) != 1 {
		t.Errorf("toLLMContents(toolMsg) length = %d, expected 1", len(contents))
	} else {
		content := contents[0]
		if content.Type != llm.ContentTypeToolResult {
			t.Errorf("toLLMContents(toolMsg)[0].Type = %v, expected %v", content.Type, llm.ContentTypeToolResult)
		}
	}

	// Test regular message with text
	textMsg := openai.ChatCompletionMessage{
		Role:    "assistant",
		Content: "Hello, world!",
	}
	contents = toLLMContents(textMsg)
	if len(contents) != 1 {
		t.Errorf("toLLMContents(textMsg) length = %d, expected 1", len(contents))
	} else {
		content := contents[0]
		if content.Type != llm.ContentTypeText {
			t.Errorf("toLLMContents(textMsg)[0].Type = %v, expected %v", content.Type, llm.ContentTypeText)
		}
		if content.Text != "Hello, world!" {
			t.Errorf("toLLMContents(textMsg)[0].Text = %q, expected %q", content.Text, "Hello, world!")
		}
	}

	// Test message with tool calls
	toolCallMsg := openai.ChatCompletionMessage{
		Role:    "assistant",
		Content: "",
		ToolCalls: []openai.ToolCall{
			{
				ID:   "tool-call-1",
				Type: openai.ToolTypeFunction,
				Function: openai.FunctionCall{
					Name:      "get_weather",
					Arguments: `{"location": "New York"}`,
				},
			},
		},
	}
	contents = toLLMContents(toolCallMsg)
	if len(contents) != 1 {
		t.Errorf("toLLMContents(toolCallMsg) length = %d, expected 1", len(contents))
	} else {
		content := contents[0]
		if content.Type != llm.ContentTypeToolUse {
			t.Errorf("toLLMContents(toolCallMsg)[0].Type = %v, expected %v", content.Type, llm.ContentTypeToolUse)
		}
	}

	// Test empty message
	emptyMsg := openai.ChatCompletionMessage{
		Role:    "assistant",
		Content: "",
	}
	contents = toLLMContents(emptyMsg)
	if len(contents) != 1 {
		t.Errorf("toLLMContents(emptyMsg) length = %d, expected 1", len(contents))
	} else {
		content := contents[0]
		if content.Type != llm.ContentTypeText {
			t.Errorf("toLLMContents(emptyMsg)[0].Type = %v, expected %v", content.Type, llm.ContentTypeText)
		}
		if content.Text != "" {
			t.Errorf("toLLMContents(emptyMsg)[0].Text = %q, expected empty string", content.Text)
		}
	}
}

func TestFromLLMToolChoice(t *testing.T) {
	// Test nil tool choice
	result := fromLLMToolChoice(nil)
	if result != nil {
		t.Errorf("fromLLMToolChoice(nil) = %v, expected nil", result)
	}

	// Test specific tool choice
	toolChoice := &llm.ToolChoice{
		Type: llm.ToolChoiceTypeTool,
		Name: "get_weather",
	}
	result = fromLLMToolChoice(toolChoice)
	if toolChoiceResult, ok := result.(openai.ToolChoice); !ok {
		t.Errorf("fromLLMToolChoice(tool) result type = %T, expected openai.ToolChoice", result)
	} else {
		if toolChoiceResult.Type != openai.ToolTypeFunction {
			t.Errorf("ToolChoice.Type = %q, expected %q", toolChoiceResult.Type, openai.ToolTypeFunction)
		}
		if toolChoiceResult.Function.Name != "get_weather" {
			t.Errorf("ToolChoice.Function.Name = %q, expected %q", toolChoiceResult.Function.Name, "get_weather")
		}
	}

	// Test auto tool choice
	autoChoice := &llm.ToolChoice{Type: llm.ToolChoiceTypeAuto}
	result = fromLLMToolChoice(autoChoice)
	if result != "auto" {
		t.Errorf("fromLLMToolChoice(auto) = %v, expected %q", result, "auto")
	}

	// Test any tool choice (OpenAI uses "required" for must-call-any-tool)
	anyChoice := &llm.ToolChoice{Type: llm.ToolChoiceTypeAny}
	result = fromLLMToolChoice(anyChoice)
	if result != "required" {
		t.Errorf("fromLLMToolChoice(any) = %v, expected %q", result, "required")
	}

	// Test none tool choice
	noneChoice := &llm.ToolChoice{Type: llm.ToolChoiceTypeNone}
	result = fromLLMToolChoice(noneChoice)
	if result != "none" {
		t.Errorf("fromLLMToolChoice(none) = %v, expected %q", result, "none")
	}
}

func TestFromLLMMessage(t *testing.T) {
	// Test regular message with text content
	textMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Hello, world!"},
		},
	}
	messages := fromLLMMessage(textMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(textMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "user" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "user")
		}
		if msg.Content != "Hello, world!" {
			t.Errorf("message.Content = %q, expected %q", msg.Content, "Hello, world!")
		}
		if len(msg.ToolCalls) != 0 {
			t.Errorf("message.ToolCalls length = %d, expected 0", len(msg.ToolCalls))
		}
	}

	// Test user message with text and image content
	imageMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "What is in this image?"},
			{Type: llm.ContentTypeText, MediaType: "image/png", Data: "abc123"},
		},
	}
	messages = fromLLMMessage(imageMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(imageMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Content != "" {
			t.Errorf("image message Content = %q, expected empty string", msg.Content)
		}
		if len(msg.MultiContent) != 2 {
			t.Fatalf("image message MultiContent length = %d, expected 2", len(msg.MultiContent))
		}
		if msg.MultiContent[0].Type != openai.ChatMessagePartTypeText || msg.MultiContent[0].Text != "What is in this image?" {
			t.Errorf("unexpected text part: %+v", msg.MultiContent[0])
		}
		if msg.MultiContent[1].Type != openai.ChatMessagePartTypeImageURL {
			t.Errorf("second part type = %q, expected image_url", msg.MultiContent[1].Type)
		}
		if msg.MultiContent[1].ImageURL == nil || msg.MultiContent[1].ImageURL.URL != "data:image/png;base64,abc123" {
			t.Errorf("unexpected image URL: %+v", msg.MultiContent[1].ImageURL)
		}
	}

	// Test user message with image only
	imageOnlyMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, MediaType: "image/png", Data: "imageonly"},
		},
	}
	messages = fromLLMMessage(imageOnlyMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(imageOnlyMsg) length = %d, expected 1", len(messages))
	} else if len(messages[0].MultiContent) != 1 || messages[0].MultiContent[0].ImageURL == nil || messages[0].MultiContent[0].ImageURL.URL != "data:image/png;base64,imageonly" {
		t.Errorf("unexpected image-only message: %+v", messages[0])
	}

	// Test user message with multiple images preserves order
	multiImageMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, MediaType: "image/png", Data: "first"},
			{Type: llm.ContentTypeText, Text: "between"},
			{Type: llm.ContentTypeText, MediaType: "image/jpeg", Data: "second"},
		},
	}
	messages = fromLLMMessage(multiImageMsg)
	if len(messages) != 1 || len(messages[0].MultiContent) != 3 {
		t.Fatalf("unexpected multi-image message: %+v", messages)
	}
	if messages[0].MultiContent[0].ImageURL.URL != "data:image/png;base64,first" || messages[0].MultiContent[1].Text != "between" || messages[0].MultiContent[2].ImageURL.URL != "data:image/jpeg;base64,second" {
		t.Errorf("multi-image order not preserved: %+v", messages[0].MultiContent)
	}

	// Test assistant message with tool use
	toolMsg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolUse,
				ID:        "tool-call-1",
				ToolName:  "get_weather",
				ToolInput: json.RawMessage(`{"location": "New York"}`),
			},
		},
	}
	messages = fromLLMMessage(toolMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "assistant" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "assistant")
		}
		if msg.Content != "" {
			t.Errorf("message.Content = %q, expected empty string", msg.Content)
		}
		if len(msg.ToolCalls) != 1 {
			t.Errorf("message.ToolCalls length = %d, expected 1", len(msg.ToolCalls))
		} else {
			tc := msg.ToolCalls[0]
			if tc.ID != "tool-call-1" {
				t.Errorf("toolCall.ID = %q, expected %q", tc.ID, "tool-call-1")
			}
			if tc.Function.Name != "get_weather" {
				t.Errorf("toolCall.Function.Name = %q, expected %q", tc.Function.Name, "get_weather")
			}
		}
	}

	// Test message with tool result
	toolResultMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-1",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Sunny"},
					{Type: llm.ContentTypeText, Text: "72°F"},
				},
			},
		},
	}
	messages = fromLLMMessage(toolResultMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolResultMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		expectedContent := "Sunny\n72°F"
		if msg.Content != expectedContent {
			t.Errorf("message.Content = %q, expected %q", msg.Content, expectedContent)
		}
		if msg.ToolCallID != "tool-call-1" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-1")
		}
	}

	// Test message with tool result containing image
	toolResultImageMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-image",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Screenshot captured"},
					{Type: llm.ContentTypeText, MediaType: "image/jpeg", Data: "xyz789"},
				},
			},
		},
	}
	messages = fromLLMMessage(toolResultImageMsg)
	if len(messages) != 2 {
		t.Errorf("fromLLMMessage(toolResultImageMsg) length = %d, expected 2", len(messages))
	} else {
		if messages[0].Role != "tool" || messages[0].Content != "Screenshot captured" || messages[0].ToolCallID != "tool-call-image" {
			t.Errorf("unexpected tool result message: %+v", messages[0])
		}
		if messages[1].Role != "user" {
			t.Errorf("image follow-up role = %q, expected user", messages[1].Role)
		}
		if len(messages[1].MultiContent) != 2 {
			t.Fatalf("image follow-up MultiContent length = %d, expected 2", len(messages[1].MultiContent))
		}
		if messages[1].MultiContent[1].ImageURL == nil || messages[1].MultiContent[1].ImageURL.URL != "data:image/jpeg;base64,xyz789" {
			t.Errorf("unexpected tool image URL: %+v", messages[1].MultiContent[1].ImageURL)
		}
	}

	// Test message with image-only tool result
	toolResultImageOnlyMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-image-only",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, MediaType: "image/png", Data: "onlyimage"},
				},
			},
		},
	}
	messages = fromLLMMessage(toolResultImageOnlyMsg)
	if len(messages) != 2 {
		t.Errorf("fromLLMMessage(toolResultImageOnlyMsg) length = %d, expected 2", len(messages))
	} else {
		if messages[0].Role != "tool" || messages[0].Content != " " || messages[0].ToolCallID != "tool-call-image-only" {
			t.Errorf("unexpected image-only tool message: %+v", messages[0])
		}
		if messages[1].Role != "user" || len(messages[1].MultiContent) != 2 || messages[1].MultiContent[1].ImageURL.URL != "data:image/png;base64,onlyimage" {
			t.Errorf("unexpected image-only follow-up: %+v", messages[1])
		}
	}

	// Test tool-result image stays adjacent to its originating tool result before regular content
	toolResultWithRegularMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-adjacent",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Screenshot captured"},
					{Type: llm.ContentTypeText, MediaType: "image/png", Data: "adjacent"},
				},
			},
			{Type: llm.ContentTypeText, Text: "regular text"},
		},
	}
	messages = fromLLMMessage(toolResultWithRegularMsg)
	if len(messages) != 3 {
		t.Fatalf("fromLLMMessage(toolResultWithRegularMsg) length = %d, expected 3", len(messages))
	}
	if messages[0].Role != "tool" || messages[1].Role != "user" || len(messages[1].MultiContent) != 2 || messages[2].Content != "regular text" {
		t.Errorf("tool image is not adjacent before regular content: %+v", messages)
	}

	// Test parallel tool results keep all tool-role messages contiguous before image user messages
	parallelToolImageMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "call-read-image",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Image read"},
					{Type: llm.ContentTypeText, MediaType: "image/png", Data: "imgA"},
				},
			},
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "call-bash",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "bash ok"},
				},
			},
			{Type: llm.ContentTypeText, Text: "trailing text"},
		},
	}
	messages = fromLLMMessage(parallelToolImageMsg)
	if len(messages) != 4 {
		t.Fatalf("fromLLMMessage(parallelToolImageMsg) length = %d, expected 4", len(messages))
	}
	if messages[0].Role != "tool" || messages[0].ToolCallID != "call-read-image" ||
		messages[1].Role != "tool" || messages[1].ToolCallID != "call-bash" ||
		messages[2].Role != "user" || len(messages[2].MultiContent) != 2 ||
		messages[3].Role != "user" || messages[3].Content != "trailing text" {
		t.Errorf("parallel tool results did not keep tool messages contiguous: %+v", messages)
	}

	// Test message with tool result and error
	toolResultErrorMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-1",
				ToolError: true,
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "API error"},
				},
			},
		},
	}
	messages = fromLLMMessage(toolResultErrorMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolResultErrorMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		expectedContent := "error: API error"
		if msg.Content != expectedContent {
			t.Errorf("message.Content = %q, expected %q", msg.Content, expectedContent)
		}
		if msg.ToolCallID != "tool-call-1" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-1")
		}
	}

	// Test message with both regular content and tool result
	mixedMsg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "The weather is:"},
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-1",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Sunny"},
				},
			},
		},
	}
	messages = fromLLMMessage(mixedMsg)
	if len(messages) != 2 {
		t.Errorf("fromLLMMessage(mixedMsg) length = %d, expected 2", len(messages))
	} else {
		// First message should be the tool result
		toolMsg := messages[0]
		if toolMsg.Role != "tool" {
			t.Errorf("first message.Role = %q, expected %q", toolMsg.Role, "tool")
		}
		if toolMsg.Content != "Sunny" {
			t.Errorf("first message.Content = %q, expected %q", toolMsg.Content, "Sunny")
		}

		// Second message should be the regular content
		regularMsg := messages[1]
		if regularMsg.Role != "assistant" {
			t.Errorf("second message.Role = %q, expected %q", regularMsg.Role, "assistant")
		}
		if regularMsg.Content != "The weather is:" {
			t.Errorf("second message.Content = %q, expected %q", regularMsg.Content, "The weather is:")
		}
	}
}

func TestFromLLMMessageFiltersServerSideContent(t *testing.T) {
	// Server-side content blocks (e.g., Anthropic web search) should be
	// stripped when converting to OpenAI messages.
	msg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Let me search for that."},
			{Type: llm.ContentTypeServerToolUse, ID: "srvtoolu_123", ToolName: "web_search"},
			{Type: llm.ContentTypeWebSearchToolResult, ID: "srvtoolu_123"},
			{Type: llm.ContentTypeText, Text: "Here are the results."},
		},
	}
	messages := fromLLMMessage(msg)
	if len(messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(messages))
	}
	got := messages[0].Content
	want := "Let me search for that.\nHere are the results."
	if got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
	if len(messages[0].ToolCalls) != 0 {
		t.Errorf("expected no tool calls, got %d", len(messages[0].ToolCalls))
	}
}

func TestServerSideToolsFilteredFromOAIRequest(t *testing.T) {
	// Server-side tools must not be sent to OpenAI.
	tools := []*llm.Tool{
		{
			Name:        "bash",
			Description: "Run a command",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		},
		{
			Name:       "web_search",
			Type:       "web_search_20250305",
			ServerSide: true,
		},
	}
	var oaiTools []openai.Tool
	for _, t := range tools {
		if t.ServerSide {
			continue
		}
		oaiTools = append(oaiTools, fromLLMTool(t))
	}
	if len(oaiTools) != 1 {
		t.Fatalf("expected 1 tool, got %d", len(oaiTools))
	}
	if oaiTools[0].Function.Name != "bash" {
		t.Errorf("expected tool name %q, got %q", "bash", oaiTools[0].Function.Name)
	}
}

func TestFromLLMTool(t *testing.T) {
	tool := &llm.Tool{
		Name:        "get_weather",
		Description: "Get the current weather for a location",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {"location": {"type": "string"}}}`),
	}
	openaiTool := fromLLMTool(tool)
	if openaiTool.Type != openai.ToolTypeFunction {
		t.Errorf("fromLLMTool().Type = %q, expected %q", openaiTool.Type, openai.ToolTypeFunction)
	}
	if openaiTool.Function.Name != "get_weather" {
		t.Errorf("fromLLMTool().Function.Name = %q, expected %q", openaiTool.Function.Name, "get_weather")
	}
	if openaiTool.Function.Description != "Get the current weather for a location" {
		t.Errorf("fromLLMTool().Function.Description = %q, expected %q", openaiTool.Function.Description, "Get the current weather for a location")
	}
	// Note: Parameters is stored as json.RawMessage (byte slice), so we can't directly compare as string
	// The important thing is that it's not nil and was assigned
	if openaiTool.Function.Parameters == nil {
		t.Errorf("fromLLMTool().Function.Parameters should not be nil")
	}
}

func TestToLLMUsage(t *testing.T) {
	// Test usage conversion
	openaiUsage := openai.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
	}
	usage := toLLMUsage(chatCompletionUsageFromOpenAI(openaiUsage))
	if usage.InputTokens != 100 {
		t.Errorf("toLLMUsage().InputTokens = %d, expected 100", usage.InputTokens)
	}
	if usage.OutputTokens != 50 {
		t.Errorf("toLLMUsage().OutputTokens = %d, expected 50", usage.OutputTokens)
	}
	if usage.CacheReadInputTokens != 0 {
		t.Errorf("toLLMUsage().CacheReadInputTokens = %d, expected 0", usage.CacheReadInputTokens)
	}

	// Test with prompt tokens details
	openaiUsageWithDetails := openai.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		PromptTokensDetails: &openai.PromptTokensDetails{
			CachedTokens: 25,
		},
	}
	usage = toLLMUsage(chatCompletionUsageFromOpenAI(openaiUsageWithDetails))
	// InputTokens should be non-cached portion: 100 - 25 = 75
	if usage.InputTokens != 75 {
		t.Errorf("toLLMUsage().InputTokens = %d, expected 75", usage.InputTokens)
	}
	if usage.CacheReadInputTokens != 25 {
		t.Errorf("toLLMUsage().CacheReadInputTokens = %d, expected 25", usage.CacheReadInputTokens)
	}
	// CacheCreationInputTokens should be 0 (go-openai does not decode cache_write_tokens)
	if usage.CacheCreationInputTokens != 0 {
		t.Errorf("toLLMUsage().CacheCreationInputTokens = %d, expected 0", usage.CacheCreationInputTokens)
	}
	// TotalInputTokens should equal the original PromptTokens (100)
	if usage.TotalInputTokens() != 100 {
		t.Errorf("toLLMUsage().TotalInputTokens() = %d, expected 100", usage.TotalInputTokens())
	}
}

func TestToLLMResponse(t *testing.T) {
	// Create a service instance
	service := &Service{}

	// Test response with no choices
	emptyResponse := &openai.ChatCompletionResponse{
		ID:    "test-id",
		Model: "gpt-4.1",
	}
	response := service.toLLMResponse(emptyResponse)
	if response.ID != "test-id" {
		t.Errorf("toLLMResponse().ID = %q, expected %q", response.ID, "test-id")
	}
	if response.Model != "gpt-4.1" {
		t.Errorf("toLLMResponse().Model = %q, expected %q", response.Model, "gpt-4.1")
	}
	if response.Role != llm.MessageRoleAssistant {
		t.Errorf("toLLMResponse().Role = %v, expected %v", response.Role, llm.MessageRoleAssistant)
	}
	if len(response.Content) != 0 {
		t.Errorf("toLLMResponse().Content length = %d, expected 0", len(response.Content))
	}

	// Test response with a choice
	choiceResponse := &openai.ChatCompletionResponse{
		ID:    "test-id-2",
		Model: "gpt-4.1",
		Choices: []openai.ChatCompletionChoice{
			{
				Message: openai.ChatCompletionMessage{
					Role:    "assistant",
					Content: "Hello, world!",
				},
				FinishReason: openai.FinishReasonStop,
			},
		},
		Usage: openai.Usage{
			PromptTokens:     100,
			CompletionTokens: 50,
		},
	}
	response = service.toLLMResponse(choiceResponse)
	if response.ID != "test-id-2" {
		t.Errorf("toLLMResponse().ID = %q, expected %q", response.ID, "test-id-2")
	}
	if response.Model != "gpt-4.1" {
		t.Errorf("toLLMResponse().Model = %q, expected %q", response.Model, "gpt-4.1")
	}
	if response.Role != llm.MessageRoleAssistant {
		t.Errorf("toLLMResponse().Role = %v, expected %v", response.Role, llm.MessageRoleAssistant)
	}
	if len(response.Content) != 1 {
		t.Errorf("toLLMResponse().Content length = %d, expected 1", len(response.Content))
	} else {
		content := response.Content[0]
		if content.Type != llm.ContentTypeText {
			t.Errorf("response.Content[0].Type = %v, expected %v", content.Type, llm.ContentTypeText)
		}
		if content.Text != "Hello, world!" {
			t.Errorf("response.Content[0].Text = %q, expected %q", content.Text, "Hello, world!")
		}
	}
	if response.StopReason != llm.StopReasonStopSequence {
		t.Errorf("toLLMResponse().StopReason = %v, expected %v", response.StopReason, llm.StopReasonStopSequence)
	}
	if response.Usage.InputTokens != 100 {
		t.Errorf("toLLMResponse().Usage.InputTokens = %d, expected 100", response.Usage.InputTokens)
	}
	if response.Usage.OutputTokens != 50 {
		t.Errorf("toLLMResponse().Usage.OutputTokens = %d, expected 50", response.Usage.OutputTokens)
	}
}

func TestFromLLMSystem(t *testing.T) {
	// Test empty system content
	messages := fromLLMSystem(nil)
	if messages != nil {
		t.Errorf("fromLLMSystem(nil) = %v, expected nil", messages)
	}

	// Test empty slice
	messages = fromLLMSystem([]llm.SystemContent{})
	if messages != nil {
		t.Errorf("fromLLMSystem([]) = %v, expected nil", messages)
	}

	// Test single system content
	systemContent := []llm.SystemContent{
		{Text: "You are a helpful assistant."},
	}
	messages = fromLLMSystem(systemContent)
	if len(messages) != 1 {
		t.Errorf("fromLLMSystem(single) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "system" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "system")
		}
		if msg.Content != "You are a helpful assistant." {
			t.Errorf("message.Content = %q, expected %q", msg.Content, "You are a helpful assistant.")
		}
	}

	// Test multiple system content
	multiSystemContent := []llm.SystemContent{
		{Text: "You are a helpful assistant."},
		{Text: "Be concise in your responses."},
	}
	messages = fromLLMSystem(multiSystemContent)
	if len(messages) != 1 {
		t.Errorf("fromLLMSystem(multiple) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "system" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "system")
		}
		expectedContent := "You are a helpful assistant.\nBe concise in your responses."
		if msg.Content != expectedContent {
			t.Errorf("message.Content = %q, expected %q", msg.Content, expectedContent)
		}
	}

	// Test system content with empty text
	emptySystemContent := []llm.SystemContent{
		{Text: ""},
		{Text: "You are a helpful assistant."},
		{Text: ""},
	}
	messages = fromLLMSystem(emptySystemContent)
	if len(messages) != 1 {
		t.Errorf("fromLLMSystem(with empty) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "system" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "system")
		}
		if msg.Content != "You are a helpful assistant." {
			t.Errorf("message.Content = %q, expected %q", msg.Content, "You are a helpful assistant.")
		}
	}

	// Test system content with all empty text (should return nil)
	allEmptySystemContent := []llm.SystemContent{
		{Text: ""},
		{Text: ""},
		{Text: ""},
	}
	messages = fromLLMSystem(allEmptySystemContent)
	if messages != nil {
		t.Errorf("fromLLMSystem(all empty) = %v, expected nil", messages)
	}
}

func TestFromLLMMessageEdgeCases(t *testing.T) {
	// Test message with tool results containing empty text
	toolResultMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-1",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: ""},
				},
			},
		},
	}
	messages := fromLLMMessage(toolResultMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolResultMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		// Should be " " (space) when empty to avoid omitempty issues
		if msg.Content != " " {
			t.Errorf("message.Content = %q, expected %q", msg.Content, " ")
		}
		if msg.ToolCallID != "tool-call-1" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-1")
		}
	}

	// Test message with tool results containing only whitespace
	toolResultWhitespaceMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-2",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "   \n\t  "},
				},
			},
		},
	}
	messages = fromLLMMessage(toolResultWhitespaceMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolResultWhitespaceMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		// Should be " " (space) when only whitespace to avoid omitempty issues
		if msg.Content != " " {
			t.Errorf("message.Content = %q, expected %q", msg.Content, " ")
		}
		if msg.ToolCallID != "tool-call-2" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-2")
		}
	}

	// Test message with tool error but empty content
	toolErrorEmptyMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-3",
				ToolError: true,
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: ""},
				},
			},
		},
	}
	messages = fromLLMMessage(toolErrorEmptyMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolErrorEmptyMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		expectedContent := "error: tool execution failed"
		if msg.Content != expectedContent {
			t.Errorf("message.Content = %q, expected %q", msg.Content, expectedContent)
		}
		if msg.ToolCallID != "tool-call-3" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-3")
		}
	}

	// Test message with tool error and content
	toolErrorWithContentMsg := llm.Message{
		Role: llm.MessageRoleUser,
		Content: []llm.Content{
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-4",
				ToolError: true,
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "something went wrong"},
				},
			},
		},
	}
	messages = fromLLMMessage(toolErrorWithContentMsg)
	if len(messages) != 1 {
		t.Errorf("fromLLMMessage(toolErrorWithContentMsg) length = %d, expected 1", len(messages))
	} else {
		msg := messages[0]
		if msg.Role != "tool" {
			t.Errorf("message.Role = %q, expected %q", msg.Role, "tool")
		}
		expectedContent := "error: something went wrong"
		if msg.Content != expectedContent {
			t.Errorf("message.Content = %q, expected %q", msg.Content, expectedContent)
		}
		if msg.ToolCallID != "tool-call-4" {
			t.Errorf("message.ToolCallID = %q, expected %q", msg.ToolCallID, "tool-call-4")
		}
	}

	// Test message with mixed content (regular text + tool results)
	mixedContentMsg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{
			{Type: llm.ContentTypeText, Text: "Here's the result:"},
			{
				Type:      llm.ContentTypeToolResult,
				ToolUseID: "tool-call-5",
				ToolResult: []llm.Content{
					{Type: llm.ContentTypeText, Text: "The weather is sunny"},
				},
			},
			{Type: llm.ContentTypeText, Text: "Have a nice day!"},
		},
	}
	messages = fromLLMMessage(mixedContentMsg)
	// Should produce 2 messages: one tool result message and one regular message
	if len(messages) != 2 {
		t.Errorf("fromLLMMessage(mixedContentMsg) length = %d, expected 2", len(messages))
	} else {
		// First message should be the tool result
		toolMsg := messages[0]
		if toolMsg.Role != "tool" {
			t.Errorf("first message.Role = %q, expected %q", toolMsg.Role, "tool")
		}
		if toolMsg.Content != "The weather is sunny" {
			t.Errorf("first message.Content = %q, expected %q", toolMsg.Content, "The weather is sunny")
		}
		if toolMsg.ToolCallID != "tool-call-5" {
			t.Errorf("first message.ToolCallID = %q, expected %q", toolMsg.ToolCallID, "tool-call-5")
		}

		// Second message should be the regular content
		regularMsg := messages[1]
		if regularMsg.Role != "assistant" {
			t.Errorf("second message.Role = %q, expected %q", regularMsg.Role, "assistant")
		}
		// Should combine both text contents with newline
		expectedContent := "Here's the result:\nHave a nice day!"
		if regularMsg.Content != expectedContent {
			t.Errorf("second message.Content = %q, expected %q", regularMsg.Content, expectedContent)
		}
	}
}

func TestServiceDo(t *testing.T) {
	// Create a mock OpenAI server
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("Expected path /v1/chat/completions, got %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-api-key" {
			t.Errorf("Expected Authorization header, got %s", r.Header.Get("Authorization"))
		}

		// Send a mock response
		response := openai.ChatCompletionResponse{
			ID:      "chatcmpl-test123",
			Object:  "chat.completion",
			Created: time.Now().Unix(),
			Model:   "gpt-4.1-2025-04-14",
			Choices: []openai.ChatCompletionChoice{
				{
					Index: 0,
					Message: openai.ChatCompletionMessage{
						Role:    "assistant",
						Content: "Hello! How can I help you today?",
					},
					FinishReason: "stop",
				},
			},
			Usage: openai.Usage{
				PromptTokens:     10,
				CompletionTokens: 20,
				TotalTokens:      30,
			},
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	// Create a service with the mock server
	ctx := t.Context()
	svc := &Service{
		APIKey:   "test-api-key",
		Model:    GPT41,
		ModelURL: server.URL + "/v1",
	}

	// Create a test request
	req := &llm.Request{
		Messages: []llm.Message{
			{
				Role: llm.MessageRoleUser,
				Content: []llm.Content{
					{Type: llm.ContentTypeText, Text: "Hello!"},
				},
			},
		},
	}

	// Call the Do method
	resp, err := svc.Do(ctx, req)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}

	// Verify the response
	if resp == nil {
		t.Fatal("Do() returned nil response")
	}
	if resp.Role != llm.MessageRoleAssistant {
		t.Errorf("resp.Role = %v, expected %v", resp.Role, llm.MessageRoleAssistant)
	}
	if len(resp.Content) != 1 {
		t.Errorf("resp.Content length = %d, expected 1", len(resp.Content))
	} else {
		content := resp.Content[0]
		if content.Type != llm.ContentTypeText {
			t.Errorf("content.Type = %v, expected %v", content.Type, llm.ContentTypeText)
		}
		if content.Text != "Hello! How can I help you today?" {
			t.Errorf("content.Text = %q, expected %q", content.Text, "Hello! How can I help you today?")
		}
	}
	if resp.Usage.InputTokens != 10 {
		t.Errorf("resp.Usage.InputTokens = %d, expected 10", resp.Usage.InputTokens)
	}
	if resp.Usage.OutputTokens != 20 {
		t.Errorf("resp.Usage.OutputTokens = %d, expected 20", resp.Usage.OutputTokens)
	}
}

// TestServiceDoStreamUsageCacheWrite checks that a streamed Chat Completions
// usage chunk carrying prompt_tokens_details.cache_write_tokens (GPT-5.6+)
// lands in CacheCreationInputTokens rather than being billed as plain input.
// Numbers are from a real gpt-5.6-sol call.
func TestServiceDoStreamUsageCacheWrite(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"id":"c","model":"gpt-5.6-sol","choices":[{"index":0,"delta":{"role":"assistant","content":"bye"},"finish_reason":"stop"}]}`,
			`{"id":"c","model":"gpt-5.6-sol","choices":[],"usage":{"prompt_tokens":3756,"completion_tokens":5,"total_tokens":3761,"prompt_tokens_details":{"cached_tokens":3746,"cache_write_tokens":7,"audio_tokens":0}}}`,
		}
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("gpt-5.6-sol"), ModelURL: server.URL}
	resp, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	u := resp.Usage
	if u.InputTokens != 3 || u.CacheCreationInputTokens != 7 || u.CacheReadInputTokens != 3746 || u.OutputTokens != 5 {
		t.Fatalf("usage = %+v, want in=3 write=7 read=3746 out=5", u)
	}
	if u.TotalInputTokens() != 3756 {
		t.Fatalf("TotalInputTokens() = %d, want 3756", u.TotalInputTokens())
	}
}

func TestServiceDoStreamsFireworks(t *testing.T) {
	var gotReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode req: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"id":"chatcmpl-fw","model":"accounts/fireworks/models/test","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"think "},"finish_reason":""}]}`,
			`{"id":"chatcmpl-fw","model":"accounts/fireworks/models/test","choices":[{"index":0,"delta":{"reasoning_content":"more","content":"hello "},"finish_reason":""}]}`,
			`{"id":"chatcmpl-fw","model":"accounts/fireworks/models/test","choices":[{"index":0,"delta":{"content":"world","tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"get_","arguments":"{\"city\":"}},{"index":1,"id":"call_1","type":"function","function":{"name":"ping","arguments":"{"}}]},"finish_reason":""}]}`,
			`{"id":"chatcmpl-fw","model":"accounts/fireworks/models/test","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"weather","arguments":"\"Tokyo\"}"}},{"index":1,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"chatcmpl-fw","model":"accounts/fireworks/models/test","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`,
		}
		for _, event := range events {
			if _, err := w.Write([]byte("data: " + event + "\n\n")); err != nil {
				t.Fatalf("write event: %v", err)
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	var deltas []llm.StreamDelta
	svc := &Service{
		APIKey:       "test-key",
		Model:        modelForTest("accounts/fireworks/models/test"),
		ModelURL:     server.URL,
		ProviderName: "fireworks",
	}
	resp, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(delta llm.StreamDelta) {
			deltas = append(deltas, delta)
		},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if gotReq["stream"] != true {
		t.Fatalf("stream = %#v, want true", gotReq["stream"])
	}
	streamOptions, ok := gotReq["stream_options"].(map[string]any)
	if !ok || streamOptions["include_usage"] != true {
		t.Fatalf("stream_options = %#v, want include_usage=true", gotReq["stream_options"])
	}
	wantDeltas := []llm.StreamDelta{
		{Type: "thinking", Text: "think ", Index: 0},
		{Type: "thinking", Text: "more", Index: 0},
		{Type: "text", Text: "hello ", Index: 1},
		{Type: "text", Text: "world", Index: 1},
	}
	if !reflect.DeepEqual(deltas, wantDeltas) {
		t.Fatalf("deltas = %#v, want %#v", deltas, wantDeltas)
	}
	if resp.StopReason != llm.StopReasonToolUse || resp.Usage.InputTokens != 10 || resp.Usage.OutputTokens != 20 {
		t.Fatalf("response metadata = stop %q usage %+v", resp.StopReason, resp.Usage)
	}
	if len(resp.Content) != 4 {
		t.Fatalf("content = %#v, want thinking, text, and two tool calls", resp.Content)
	}
	if resp.Content[0].Type != llm.ContentTypeThinking || resp.Content[0].Thinking != "think more" {
		t.Fatalf("thinking = %#v", resp.Content[0])
	}
	if resp.Content[1].Type != llm.ContentTypeText || resp.Content[1].Text != "hello world" {
		t.Fatalf("text = %#v", resp.Content[1])
	}
	if resp.Content[2].ToolName != "get_weather" || string(resp.Content[2].ToolInput) != `{"city":"Tokyo"}` {
		t.Fatalf("first tool = %#v", resp.Content[2])
	}
	if resp.Content[3].ToolName != "ping" || string(resp.Content[3].ToolInput) != `{}` {
		t.Fatalf("second tool = %#v", resp.Content[3])
	}
}

func TestServiceDoStreamsMalformedToolArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"bash\",\"arguments\":\"\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"{\\\"command\\\": \\\"ls\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks"}
	resp, err := svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{{Role: llm.MessageRoleUser}}, OnStream: func(llm.StreamDelta) {}})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if len(resp.Content) != 1 || string(resp.Content[0].ToolInput) != `"{\"command\": \"ls"` {
		t.Fatalf("content = %#v", resp.Content)
	}
	if _, err := json.Marshal(resp); err != nil {
		t.Fatalf("marshal streamed response: %v", err)
	}
}

func TestServiceDoRetriesIncompleteFireworksStream(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"\"}]}\n\ndata: [DONE]\n\n"))
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{{Role: llm.MessageRoleUser}}, OnStream: func(llm.StreamDelta) {}})
	if err == nil || !strings.Contains(err.Error(), "no finish reason") {
		t.Fatalf("Do() error = %v, want incomplete stream", err)
	}
	if attempts != 16 {
		t.Fatalf("attempts = %d, want 16", attempts)
	}
}

func TestServiceDoDoesNotRetryBrokenFireworksStream(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"\"}]}\n\ndata: {broken}\n\n"))
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{{Role: llm.MessageRoleUser}}, OnStream: func(llm.StreamDelta) {}})
	if err == nil {
		t.Fatal("Do() error = nil, want broken stream error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestServiceDoSendsDefaultMaxCompletionTokens(t *testing.T) {
	var gotReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode req: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(openai.ChatCompletionResponse{
			ID: "chatcmpl-test",
			Choices: []openai.ChatCompletionChoice{{
				Message:      openai.ChatCompletionMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
		})
	}))
	defer server.Close()

	svc := &Service{
		APIKey:   "test-api-key",
		Model:    modelForTest("test-model"),
		ModelURL: server.URL + "/v1",
	}

	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{
			Role:    llm.MessageRoleUser,
			Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}},
		}},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if got, ok := gotReq["max_completion_tokens"].(float64); !ok || got != DefaultMaxTokens {
		t.Fatalf("max_completion_tokens = %#v, want %d", gotReq["max_completion_tokens"], DefaultMaxTokens)
	}
	if stream, _ := gotReq["stream"].(bool); stream {
		t.Fatalf("non-Fireworks request unexpectedly enabled streaming: %#v", gotReq)
	}
}

func TestServiceDoUsesLegacyMaxTokensForCompatibleEndpoints(t *testing.T) {
	var gotReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode req: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(openai.ChatCompletionResponse{
			ID: "chatcmpl-test",
			Choices: []openai.ChatCompletionChoice{{
				Message:      openai.ChatCompletionMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
		})
	}))
	defer server.Close()

	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{
		APIKey:    "test-api-key",
		Model:     modelForTest("test-model"),
		ModelURL:  "https://api.deepseek.com/v1",
		MaxTokens: 77777,
		HTTPC:     &http.Client{Transport: rewriteHostTransport{addr: u.Host}},
	}
	if _, err := svc.Do(context.Background(), &llm.Request{Messages: []llm.Message{llm.UserStringMessage("hi")}}); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if got, ok := gotReq["max_tokens"].(float64); !ok || got != 77777 {
		t.Fatalf("max_tokens = %#v, want 77777", gotReq["max_tokens"])
	}
	if _, found := gotReq["max_completion_tokens"]; found {
		t.Fatalf("max_completion_tokens unexpectedly serialized: %#v", gotReq)
	}
}

func TestMaxOutputTokensCeiling(t *testing.T) {
	knownLimit, found := modelsdev.LookupOutputLimit("", GPT56Sol.ModelName)
	if !found {
		t.Fatalf("no catalog output limit for %s", GPT56Sol.ModelName)
	}
	for _, tc := range []struct {
		name       string
		model      string
		configured int
		want       int
	}{
		{"known zero uses catalog", GPT56Sol.ModelName, 0, knownLimit},
		{"known stale value is capped", GPT56Sol.ModelName, 200000, knownLimit},
		{"known configured value may lower", GPT56Sol.ModelName, 8192, 8192},
		{"unknown zero uses default", "custom-openai-model", 0, DefaultMaxTokens},
		{"unknown configured value is preserved", "custom-openai-model", 77777, 77777},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := maxOutputTokens("https://gateway.example/v1", tc.model, tc.configured); got != tc.want {
				t.Fatalf("maxOutputTokens() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestUsesLegacyMaxTokensFieldMatchesHostnameOnly(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{url: "https://api.deepseek.com/v1", want: true},
		{url: "https://subdomain.chutes.ai/v1", want: true},
		{url: "https://api.moonshot.cn/v1", want: true},
		{url: "https://example.com/deepseek.com/v1", want: false},
		{url: "https://example.com/v1?upstream=api.z.ai", want: false},
		{url: "https://notdeepseek.com/v1", want: false},
	} {
		if got := usesLegacyMaxTokensField(tc.url); got != tc.want {
			t.Errorf("usesLegacyMaxTokensField(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestServiceDoStreamsCompatibleProviders(t *testing.T) {
	for _, tc := range []struct {
		provider     string
		streamOption bool
		reasoningKey string
	}{
		{provider: "openrouter", streamOption: false, reasoningKey: "reasoning"},
		{provider: "openai", streamOption: true, reasoningKey: "reasoning_content"},
		{provider: "crawdesk", streamOption: true, reasoningKey: "reasoning_content"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			var gotReq map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
					t.Fatalf("decode req: %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"%s\":\"think\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":25,\"completion_tokens_details\":{\"reasoning_tokens\":20}}}\n\ndata: [DONE]\n\n", tc.reasoningKey)
			}))
			defer server.Close()

			svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: tc.provider}
			var deltas []llm.StreamDelta
			resp, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{{Role: llm.MessageRoleUser}},
				OnStream: func(delta llm.StreamDelta) { deltas = append(deltas, delta) },
			})
			if err != nil {
				t.Fatalf("Do() error = %v", err)
			}
			if resp.Usage.ReasoningTokens != 20 {
				t.Fatalf("Usage.ReasoningTokens = %d, want 20", resp.Usage.ReasoningTokens)
			}
			gotStream, _ := gotReq["stream"].(bool)
			if !gotStream {
				t.Fatalf("stream = %#v, want true", gotReq["stream"])
			}
			streamOptions, hasStreamOptions := gotReq["stream_options"].(map[string]any)
			if hasStreamOptions != tc.streamOption {
				t.Fatalf("stream_options = %#v, want present %v", gotReq["stream_options"], tc.streamOption)
			}
			if hasStreamOptions && streamOptions["include_usage"] != true {
				t.Fatalf("stream_options = %#v, want include_usage=true", streamOptions)
			}
			if len(deltas) != 2 || deltas[0].Type != "thinking" || deltas[0].Text != "think" {
				t.Fatalf("deltas = %#v, want thinking then text", deltas)
			}
		})
	}
}

func TestServiceUsesFirstBackoffForFirstRetry(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "temporary failure", http.StatusBadGateway)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var retry llm.RetryEvent
	svc := &Service{
		APIKey:   "test-key",
		Model:    GPT41,
		ModelURL: server.URL + "/v1",
		Backoff:  []time.Duration{0, time.Hour},
	}
	_, err := svc.Do(ctx, &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnRetry: func(event llm.RetryEvent) {
			retry = event
			cancel()
		},
	})
	if err == nil {
		t.Fatal("Do() error = nil, want cancellation")
	}
	if retry.Sleep != 0 {
		t.Fatalf("first retry sleep = %v, want Backoff[0] (0)", retry.Sleep)
	}
}

func TestServiceDoProxyPlainTextError(t *testing.T) {
	// Simulate a proxy returning a plain-text error (not JSON).
	// Previously this would fail to parse as *openai.APIError and
	// return immediately without retrying. Now it should be handled
	// via *openai.RequestError and retried as a 502.
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts <= 2 {
			// Return plain-text 502 like the integration proxy used to
			http.Error(w, "integration proxy: upstream request failed (trace: abc123)", http.StatusBadGateway)
			return
		}
		// Third attempt succeeds
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(openai.ChatCompletionResponse{
			ID:     "chatcmpl-test",
			Object: "chat.completion",
			Model:  "gpt-4.1",
			Choices: []openai.ChatCompletionChoice{{
				Index:        0,
				Message:      openai.ChatCompletionMessage{Role: "assistant", Content: "ok"},
				FinishReason: "stop",
			}},
		})
	}))
	defer server.Close()

	svc := &Service{
		APIKey:   "test-key",
		Model:    GPT41,
		ModelURL: server.URL + "/v1",
		Backoff:  []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
	}
	req := &llm.Request{
		Messages: []llm.Message{{
			Role:    llm.MessageRoleUser,
			Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}},
		}},
	}

	resp, err := svc.Do(t.Context(), req)
	if err != nil {
		t.Fatalf("Do() error = %v, expected success after retry", err)
	}
	if resp == nil {
		t.Fatal("Do() returned nil response")
	}
	if attempts != 3 {
		t.Errorf("expected 3 attempts (2 failures + 1 success), got %d", attempts)
	}
}

func TestServiceDoProxyPlainText4xxError(t *testing.T) {
	// A 403 plain-text error should NOT be retried.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "integration not found or not attached to this VM", http.StatusForbidden)
	}))
	defer server.Close()

	svc := &Service{
		APIKey:   "test-key",
		Model:    GPT41,
		ModelURL: server.URL + "/v1",
	}
	req := &llm.Request{
		Messages: []llm.Message{{
			Role:    llm.MessageRoleUser,
			Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}},
		}},
	}

	_, err := svc.Do(t.Context(), req)
	if err == nil {
		t.Fatal("Do() expected error for 403, got nil")
	}
	if !strings.Contains(err.Error(), "status 403") {
		t.Errorf("expected error to mention status 403, got: %v", err)
	}
	if !strings.Contains(err.Error(), "integration not found") {
		t.Errorf("expected error to contain proxy message, got: %v", err)
	}
}

func TestIsDeepSeekBaseURL(t *testing.T) {
	tests := []struct {
		url  string
		want bool
	}{
		{"https://api.deepseek.com", true},
		{"https://api.deepseek.com/v1", true},
		{"https://api.deepseek.com:443/v1", true},
		{"https://API.DeepSeek.com/v1", true},
		{"https://beta.deepseek.com", true},
		{"https://deepseek.com", true},
		{"https://api.openai.com/v1", false},
		{"https://api.fireworks.ai/inference/v1", false},
		{"https://gateway.example.com/_/gateway/openai/v1", false},
		{"", false},
		{"://bad", false},
	}
	for _, tt := range tests {
		if got := isDeepSeekBaseURL(tt.url); got != tt.want {
			t.Errorf("isDeepSeekBaseURL(%q) = %v, want %v", tt.url, got, tt.want)
		}
	}
}

func TestToLLMContentsExtractsReasoningContent(t *testing.T) {
	msg := openai.ChatCompletionMessage{
		Role:             "assistant",
		Content:          "The answer is 4.",
		ReasoningContent: "2+2 = 4 is basic arithmetic.",
	}
	contents := toLLMContents(msg)
	if len(contents) != 2 {
		t.Fatalf("got %d contents, want 2; contents=%+v", len(contents), contents)
	}
	if contents[0].Type != llm.ContentTypeThinking {
		t.Errorf("contents[0].Type = %v, want Thinking", contents[0].Type)
	}
	if contents[0].Thinking != "2+2 = 4 is basic arithmetic." {
		t.Errorf("contents[0].Thinking = %q", contents[0].Thinking)
	}
	if contents[1].Type != llm.ContentTypeText || contents[1].Text != "The answer is 4." {
		t.Errorf("contents[1] = %+v, want text 'The answer is 4.'", contents[1])
	}
}

func TestToLLMContentsReasoningWithToolCalls(t *testing.T) {
	msg := openai.ChatCompletionMessage{
		Role:             "assistant",
		ReasoningContent: "I need to call the weather tool.",
		ToolCalls: []openai.ToolCall{{
			ID: "call_1", Type: openai.ToolTypeFunction,
			Function: openai.FunctionCall{Name: "get_weather", Arguments: `{"city":"Paris"}`},
		}},
	}
	contents := toLLMContents(msg)
	if len(contents) != 2 {
		t.Fatalf("got %d contents, want 2; contents=%+v", len(contents), contents)
	}
	if contents[0].Type != llm.ContentTypeThinking {
		t.Errorf("contents[0].Type = %v, want Thinking", contents[0].Type)
	}
	if contents[1].Type != llm.ContentTypeToolUse || contents[1].ToolName != "get_weather" {
		t.Errorf("contents[1] = %+v", contents[1])
	}
}

func TestFromLLMMessageHoistsThinkingToReasoningContent(t *testing.T) {
	msg := llm.Message{
		Role: llm.MessageRoleAssistant,
		Content: []llm.Content{
			{Type: llm.ContentTypeThinking, Thinking: "Step 1: figure out the date."},
			{Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "get_date", ToolInput: []byte(`{}`)},
		},
	}
	msgs := fromLLMMessage(msg)
	if len(msgs) != 1 {
		t.Fatalf("got %d messages, want 1", len(msgs))
	}
	m := msgs[0]
	if m.ReasoningContent != "Step 1: figure out the date." {
		t.Errorf("m.ReasoningContent = %q", m.ReasoningContent)
	}
	if len(m.ToolCalls) != 1 || m.ToolCalls[0].Function.Name != "get_date" {
		t.Errorf("tool calls: %+v", m.ToolCalls)
	}
	// Thinking should NOT have leaked into Content.
	if m.Content != "" {
		t.Errorf("m.Content = %q, want empty", m.Content)
	}
}

// rewriteHostTransport forwards requests to a fixed addr while preserving the
// original Host on the request, so URL-based provider detection still triggers.
type rewriteHostTransport struct{ addr string }

func (r rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme = "http"
	req.URL.Host = r.addr
	req.Host = r.addr
	return http.DefaultTransport.RoundTrip(req)
}

func TestServiceDoDeepSeekReasoningReplay(t *testing.T) {
	for _, tt := range []struct {
		name   string
		model  string
		replay ReasoningReplay
		want   string
	}{
		{name: "legacy chat model auto", model: "deepseek-chat", want: "stored reasoning"},
		{name: "legacy reasoner model auto", model: "deepseek-reasoner", want: "stored reasoning"},
		{name: "known snapshot model auto", model: "deepseek-v4-pro", want: "stored reasoning"},
		{name: "explicit none uses empty schema field", model: "deepseek-chat", replay: ReasoningReplayNone, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got struct {
				Messages []struct {
					Role             string            `json:"role"`
					ReasoningContent *string           `json:"reasoning_content"`
					ToolCalls        []openai.ToolCall `json:"tool_calls"`
				} `json:"messages"`
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "x", Model: tt.model, Choices: []openai.ChatCompletionChoice{{
					Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
				}}})
			}))
			defer server.Close()

			u, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			svc := &Service{
				APIKey: "k", Model: modelForTest(tt.model), ModelURL: "https://api.deepseek.com",
				HTTPC: &http.Client{Transport: rewriteHostTransport{addr: u.Host}}, ReasoningReplay: tt.replay,
			}
			_, err = svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{{
				Role: llm.MessageRoleAssistant,
				Content: []llm.Content{
					{Type: llm.ContentTypeThinking, Thinking: "stored reasoning"},
					{Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: json.RawMessage(`{}`)},
				},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Messages) != 1 || len(got.Messages[0].ToolCalls) != 1 || got.Messages[0].ReasoningContent == nil || *got.Messages[0].ReasoningContent != tt.want {
				t.Fatalf("messages = %+v, want reasoning_content %q", got.Messages, tt.want)
			}
		})
	}
}

func TestServiceDoDeepSeekEmptyReasoningWhenNoThinking(t *testing.T) {
	// Legacy/replayed assistant messages without a thinking block still need
	// a reasoning_content field on tool_calls or DeepSeek returns 400.
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		resp := openai.ChatCompletionResponse{ID: "x", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	u, _ := url.Parse(server.URL)
	httpc := &http.Client{Transport: rewriteHostTransport{addr: u.Host}}
	svc := &Service{
		APIKey:   "k",
		Model:    modelForTest("deepseek-v4-pro"),
		ModelURL: "https://api.deepseek.com",
		HTTPC:    httpc,
	}

	req := &llm.Request{
		Messages: []llm.Message{
			{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
				Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: []byte(`{}`),
			}}},
			{Role: llm.MessageRoleUser, Content: []llm.Content{{
				Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
				ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "r"}},
			}}},
		},
	}
	if _, err := svc.Do(t.Context(), req); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if !strings.Contains(string(gotBody), `"reasoning_content":""`) {
		t.Errorf("expected empty reasoning_content in body, got: %s", gotBody)
	}
}

func TestServiceDoReasoningContentResponseRoundTrip(t *testing.T) {
	calls := 0
	var secondBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "first", Choices: []openai.ChatCompletionChoice{{
				Message: openai.ChatCompletionMessage{
					Role: "assistant", ReasoningContent: "Inspect the result.",
					ToolCalls: []openai.ToolCall{{
						ID: "call_1", Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{Name: "x", Arguments: `{}`},
					}},
				},
				FinishReason: "tool_calls",
			}}})
			return
		}
		secondBody = body
		_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "second", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}})
	}))
	defer server.Close()

	svc := &Service{
		APIKey: "k", Model: modelForTest("glm-5p2"), ModelURL: server.URL,
		ReasoningReplay: "reasoning_content",
	}
	user := llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "use x"}}}
	first, err := svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{user}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Content) != 2 || first.Content[0].Thinking != "Inspect the result." {
		t.Fatalf("first response content = %+v", first.Content)
	}
	toolResult := llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{
		Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
		ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "done"}},
	}}}
	if _, err := svc.Do(t.Context(), &llm.Request{Messages: []llm.Message{user, first.ToMessage(), toolResult}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secondBody), `"reasoning_content":"Inspect the result."`) {
		t.Fatalf("second request did not replay response reasoning: %s", secondBody)
	}
}

func TestServiceDoReplaysReasoningContent(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "x", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}})
	}))
	defer server.Close()

	svc := &Service{
		APIKey: "k", Model: modelForTest("glm-5p2"), ModelURL: server.URL,
		ReasoningReplay: "reasoning_content",
	}
	req := &llm.Request{Messages: []llm.Message{
		{Role: llm.MessageRoleAssistant, Content: []llm.Content{
			{Type: llm.ContentTypeThinking, Thinking: "I should call the tool."},
			{Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: []byte(`{}`)},
		}},
		{Role: llm.MessageRoleUser, Content: []llm.Content{{
			Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
			ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "r"}},
		}}},
	}}
	if _, err := svc.Do(t.Context(), req); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if !strings.Contains(string(gotBody), `"reasoning_content":"I should call the tool."`) {
		t.Fatalf("reasoning_content not replayed: %s", gotBody)
	}
}

func TestServiceDoReasoningContentReplayAddsEmptyToolField(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "x", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}})
	}))
	defer server.Close()

	svc := &Service{
		APIKey: "k", Model: modelForTest("glm-5p2"), ModelURL: server.URL,
		ReasoningReplay: "reasoning_content",
	}
	req := &llm.Request{Messages: []llm.Message{
		{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
			Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: []byte(`{}`),
		}}},
		{Role: llm.MessageRoleUser, Content: []llm.Content{{
			Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
			ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "r"}},
		}}},
	}}
	if _, err := svc.Do(t.Context(), req); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if !strings.Contains(string(gotBody), `"reasoning_content":""`) {
		t.Fatalf("empty reasoning field missing: %s", gotBody)
	}
}

func TestServiceDoDisabledReasoningReplayOmitsEmptyField(t *testing.T) {
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openai.ChatCompletionResponse{ID: "x", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}})
	}))
	defer server.Close()

	svc := &Service{
		APIKey: "k", Model: modelForTest("glm-5p2"), ModelURL: server.URL,
		ReasoningReplay: "none",
	}
	req := &llm.Request{Messages: []llm.Message{
		{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
			Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: []byte(`{}`),
		}}},
		{Role: llm.MessageRoleUser, Content: []llm.Content{{
			Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
			ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "r"}},
		}}},
	}}
	if _, err := svc.Do(t.Context(), req); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if strings.Contains(string(gotBody), `"reasoning_content"`) {
		t.Fatalf("disabled replay added empty field: %s", gotBody)
	}
}

func TestServiceDoNonDeepSeekStripsReasoningContent(t *testing.T) {
	// reasoning_content is a DeepSeek extension. Don't forward it to OpenAI
	// (or anyone else) — they may reject it or silently misinterpret it.
	// This also covers the case of a gateway URL like
	// https://gateway.exe.dev/_/gateway/openai/v1 which is NOT DeepSeek.
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		resp := openai.ChatCompletionResponse{ID: "x", Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop",
		}}}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	svc := &Service{APIKey: "k", Model: GPT41, ModelURL: server.URL + "/v1"}
	req := &llm.Request{
		Messages: []llm.Message{
			{Role: llm.MessageRoleAssistant, Content: []llm.Content{
				{Type: llm.ContentTypeThinking, Thinking: "some leftover CoT from a deepseek session"},
				{Type: llm.ContentTypeToolUse, ID: "call_1", ToolName: "x", ToolInput: []byte(`{}`)},
			}},
			{Role: llm.MessageRoleUser, Content: []llm.Content{{
				Type: llm.ContentTypeToolResult, ToolUseID: "call_1",
				ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: "r"}},
			}}},
		},
	}
	if _, err := svc.Do(t.Context(), req); err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if strings.Contains(string(gotBody), `"reasoning_content"`) {
		t.Errorf("non-deepseek request should not include reasoning_content; body: %s", gotBody)
	}
}

func TestServiceSupportedReasoningLevels(t *testing.T) {
	tests := []struct {
		name  string
		model Model
		want  string
	}{
		{name: "GPT-6.3 Astra", model: GPT63Astra, want: "low,medium,high,xhigh,max"},
		{name: "GPT-6.2 Astra", model: GPT62Astra, want: "low,medium,high,xhigh,max"},
		{name: "GPT-6.2 Sol", model: GPT62Sol, want: "low,medium,high,xhigh,max"},
		{name: "GPT-6 Astra", model: GPT6Astra, want: "low,medium,high,xhigh,max"},
		{name: "GPT-6.1 Sol", model: GPT61Sol, want: "low,medium,high,xhigh,max"},
		{name: "GPT-6.1 Terra", model: GPT61Terra, want: "off,low,medium,high,xhigh,max"},
		{name: "GPT-6 Sol", model: GPT6Sol, want: "off,low,medium,high,xhigh,max"},
		{name: "GPT-6 Luna", model: GPT6Luna, want: "off,low,medium,high,xhigh,max"},
		{name: "GPT 5.6", model: GPT56Sol, want: "off,low,medium,high,xhigh,max"},
		{name: "unknown", model: Model{ModelName: "totally-unknown-model"}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			levels := (&Service{Model: tt.model}).SupportedReasoningLevels()
			names := make([]string, len(levels))
			for i, level := range levels {
				names[i] = level.Name()
			}
			if got := strings.Join(names, ","); got != tt.want {
				t.Fatalf("levels = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServiceSupportsReasoningFromModelsDev(t *testing.T) {
	if (&Service{Model: GPT4o}).SupportsReasoning() {
		t.Fatal("GPT-4o chat service should not advertise reasoning")
	}
	if (&ResponsesService{Model: GPT4o}).SupportsReasoning() {
		t.Fatal("GPT-4o Responses service should not advertise reasoning")
	}
	unknown := Model{ModelName: "totally-unknown-model"}
	if !(&Service{Model: unknown}).SupportsReasoning() || !(&ResponsesService{Model: unknown}).SupportsReasoning() {
		t.Fatal("unknown models should retain reasoning support")
	}
}

// TestServiceReasoningEffort verifies that Service emits the right
// reasoning_effort field across precedence (request override beats service
// verbatim beats service default).
func TestServiceReasoningEffort(t *testing.T) {
	tests := []struct {
		name       string
		model      Model
		svcLevel   llm.ThinkingLevel
		svcEffort  string
		reqLevel   llm.ThinkingLevel
		wantEffort string // "" means absent
	}{
		{name: "all zero", wantEffort: ""},
		{name: "svc default medium", svcLevel: llm.ThinkingLevelMedium, wantEffort: "medium"},
		{name: "svc high", svcLevel: llm.ThinkingLevelHigh, wantEffort: "high"},
		{name: "svc xhigh clamped to high", svcLevel: llm.ThinkingLevelXHigh, wantEffort: "high"},
		{name: "svc max clamped to high", svcLevel: llm.ThinkingLevelMax, wantEffort: "high"},
		{name: "gpt-6 sol off sends none", model: GPT6Sol, reqLevel: llm.ThinkingLevelOff, wantEffort: "none"},
		{name: "gpt-6 luna max verbatim", model: GPT6Luna, reqLevel: llm.ThinkingLevelMax, wantEffort: "max"},
		{name: "gpt-5.6 minimal rounds to low", model: GPT56Sol, svcLevel: llm.ThinkingLevelMinimal, wantEffort: "low"},
		{name: "gpt-5.6 off sends none", model: GPT56Sol, reqLevel: llm.ThinkingLevelOff, wantEffort: "none"},
		// GLM 5.3 and DeepSeek V4.1 Flash 1017 both advertise low/high/max, so
		// minimal clamps up to the floor and medium -- a level neither offers --
		// clamps to its neighbour.
		{name: "GLM minimal rounds to low", model: GLM53Fireworks, svcLevel: llm.ThinkingLevelMinimal, wantEffort: "low"},
		{name: "GLM medium rounds to low", model: GLM53Fireworks, svcLevel: llm.ThinkingLevelMedium, wantEffort: "low"},
		{name: "DeepSeek V4.1 Flash 1017 medium rounds to low", model: DeepseekV41Flash1017Fireworks, svcLevel: llm.ThinkingLevelMedium, wantEffort: "low"},
		{name: "DeepSeek V4.1 Flash 1017 keeps max", model: DeepseekV41Flash1017Fireworks, svcLevel: llm.ThinkingLevelMax, wantEffort: "max"},
		{name: "GLM xhigh tie rounds to high", model: GLM53Fireworks, svcLevel: llm.ThinkingLevelXHigh, wantEffort: "high"},
		{name: "Kimi xhigh tie rounds to high", model: KimiK3Fireworks, svcLevel: llm.ThinkingLevelXHigh, wantEffort: "high"},
		{name: "GLM 5.3 keeps max", model: GLM53Fireworks, svcLevel: llm.ThinkingLevelMax, wantEffort: "max"},
		{name: "Kimi K3 keeps max", model: KimiK3Fireworks, svcLevel: llm.ThinkingLevelMax, wantEffort: "max"},
		{name: "svc off, svc verbatim wins", svcLevel: llm.ThinkingLevelOff, svcEffort: "verbatim", wantEffort: "verbatim"},
		{name: "req override beats svc default", svcLevel: llm.ThinkingLevelMedium, reqLevel: llm.ThinkingLevelLow, wantEffort: "low"},
		{name: "req off wins", svcLevel: llm.ThinkingLevelMedium, svcEffort: "v", reqLevel: llm.ThinkingLevelOff, wantEffort: ""},
		{name: "req level overrides configured none", svcEffort: "none", reqLevel: llm.ThinkingLevelMedium, wantEffort: "medium"},
		{name: "default uses configured none", svcEffort: "none", wantEffort: "none"},
		{name: "req off sends configured none", svcEffort: "none", reqLevel: llm.ThinkingLevelOff, wantEffort: "none"},
		{name: "req xhigh beats svc verbatim, clamped to high", svcLevel: llm.ThinkingLevelMedium, svcEffort: "v", reqLevel: llm.ThinkingLevelXHigh, wantEffort: "high"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotEffort string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req openai.ChatCompletionRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Fatalf("decode: %v", err)
				}
				gotEffort = req.ReasoningEffort
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(openai.ChatCompletionResponse{
					Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: "ok"}, FinishReason: "stop"}},
				})
			}))
			defer server.Close()

			testModel := tt.model
			if testModel.ModelName == "" {
				testModel = GPT41
			}
			svc := &Service{
				APIKey:          "k",
				Model:           testModel,
				ModelURL:        server.URL + "/v1",
				ThinkingLevel:   tt.svcLevel,
				ReasoningEffort: tt.svcEffort,
			}
			_, err := svc.Do(t.Context(), &llm.Request{
				Messages:      []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
				ThinkingLevel: tt.reqLevel,
			})
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			if gotEffort != tt.wantEffort {
				t.Errorf("reasoning_effort = %q, want %q", gotEffort, tt.wantEffort)
			}
		})
	}
}

// newHTTP2StreamResetServer serves chat completion streams over HTTP/2. While
// fail reports true, it aborts the handler, which the HTTP/2 server reports to
// the client as RST_STREAM INTERNAL_ERROR: the gateway failure seen from
// Fireworks via llm.int.exe.xyz. With partial, the reset follows a chunk.
func newHTTP2StreamResetServer(t *testing.T, partial bool, fail func() bool) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail() {
			if partial {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-partial\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\n")
				w.(http.Flusher).Flush()
			}
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"chatcmpl-ok\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func TestServiceDoRetriesResetChatCompletionStream(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(fmt.Sprintf("partial=%v", partial), func(t *testing.T) {
			attempts := 0
			server := newHTTP2StreamResetServer(t, partial, func() bool { attempts++; return attempts == 1 })

			var retries []llm.RetryEvent
			svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, HTTPC: server.Client(), ProviderName: "fireworks", Backoff: []time.Duration{0}}
			resp, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
				OnStream: func(llm.StreamDelta) {},
				OnRetry:  func(event llm.RetryEvent) { retries = append(retries, event) },
			})
			if err != nil {
				t.Fatalf("Do() error = %v, want success after retrying the reset stream", err)
			}
			if attempts != 2 {
				t.Fatalf("attempts = %d, want 2", attempts)
			}
			if len(resp.Content) != 1 || resp.Content[0].Text != "ok" {
				t.Fatalf("content = %#v, want the retried response only", resp.Content)
			}
			if len(retries) != 1 || !strings.Contains(retries[0].Err, "INTERNAL_ERROR") {
				t.Fatalf("retries = %#v, want one retry naming the stream reset", retries)
			}
		})
	}
}

func TestServiceDoExhaustedChatCompletionStreamResetsStayManuallyRetryable(t *testing.T) {
	attempts := 0
	server := newHTTP2StreamResetServer(t, true, func() bool { attempts++; return true })

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, HTTPC: server.Client(), ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if err == nil {
		t.Fatal("Do() error = nil, want exhausted retries")
	}
	if attempts != 16 {
		t.Fatalf("attempts = %d, want 16", attempts)
	}
	info, ok := llm.RequestErrorInfoFromError(err)
	if !ok || !info.Retryable || !info.NoImmediateRetry {
		t.Fatalf("RequestErrorInfo = %+v, %v; want manually retryable without an immediate loop retry", info, ok)
	}
}

func TestServiceDoChatCompletionStreamKeepsIdleStallMetadata(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	httpc := &http.Client{Transport: &llmhttp.Transport{Base: http.DefaultTransport, IdleTimeout: 10 * time.Millisecond}}
	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, HTTPC: httpc, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	info, ok := llm.RequestErrorInfoFromError(err)
	if !ok || info.IdleStallDuration != 10*time.Millisecond {
		t.Fatalf("Do() error = %v with info %+v, %v; want idle-stall metadata", err, info, ok)
	}
}

// OpenRouter sends SSE comments while a model is queued or thinking. They are
// not data, so any number of them must not end the stream.
func TestServiceDoIgnoresChatCompletionStreamKeepalives(t *testing.T) {
	const keepalives = 1000
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		keepalive := strings.Repeat(": OPENROUTER PROCESSING\n\n", keepalives)
		fmt.Fprint(w, keepalive)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello \"}}]}\n\n")
		fmt.Fprint(w, keepalive)
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"world\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, keepalive)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("openrouter/pareto-code"), ModelURL: server.URL, ProviderName: "openrouter", Backoff: []time.Duration{0}}
	resp, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if len(resp.Content) != 1 || resp.Content[0].Text != "hello world" {
		t.Fatalf("content = %#v, want hello world", resp.Content)
	}
}

// TestServiceDoClassifiesFailedChatCompletionStreams fails the first attempt
// with status (default 200) and body (Content-Type json when it starts with
// "{"); later attempts succeed.
func TestServiceDoClassifiesFailedChatCompletionStreams(t *testing.T) {
	const partial = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n"
	// A keepalive comment before an error must not hide it.
	const keepalive = ": OPENROUTER PROCESSING\n\n"
	tests := []struct {
		name         string
		status       int
		body         string
		wantAttempts int
		wantErr      string // for terminal failures
	}{
		{"permanent", 0, partial + keepalive + `data: {"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}` + "\n\n", 1, "Incorrect API key provided"},
		{"transient", 0, partial + keepalive + `data: {"error":{"message":"The server had an error","type":"server_error","code":"server_error"}}` + "\n\n", 2, ""},
		// OpenRouter puts mid-stream errors beside a choice that finishes with "error".
		{"openrouter transient", 0, partial + keepalive + `data: {"id":"gen-1","error":{"code":502,"message":"Provider disconnected"},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"error"}]}` + "\n\n", 2, ""},
		{"openrouter permanent", 0, partial + `data: {"id":"gen-1","error":{"code":400,"message":"Bad tool schema"},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"error"}]}` + "\n\n", 1, "Bad tool schema"},
		{"finish reason error", 0, partial + "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"error\"}]}\n\ndata: [DONE]\n\n", 2, ""},
		{"cut mid-event", 0, partial + "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"par", 2, ""},
		{"cut after finish", 0, partial + "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DO", 1, ""},
		{"malformed final event", 0, partial + "data: {broken}", 1, "invalid character"},
		{"json completion", 0, `{"choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`, 1, "not an event stream"},
		{"json transient", 0, `{"error":{"message":"Overloaded","type":"server_error","code":"server_error"}}`, 2, ""},
		{"json permanent", 0, `{"error":{"message":"Model not found","type":"invalid_request_error","code":"model_not_found"}}`, 1, "Model not found"},
		{"spaced done", 0, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata:  [DONE] \n\n", 1, ""},
		{"plain text 502", http.StatusBadGateway, "upstream connect error", 2, ""},
		{"json 400", http.StatusBadRequest, `{"error":{"message":"Bad schema","type":"invalid_request_error"}}`, 1, "Bad schema"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts++
				if attempts == 1 && strings.HasPrefix(tt.body, "{") {
					w.Header().Set("Content-Type", "application/json")
				} else {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if attempts == 1 {
					w.WriteHeader(cmp.Or(tt.status, http.StatusOK))
					fmt.Fprint(w, tt.body)
					return
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()

			svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
			_, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
				OnStream: func(llm.StreamDelta) {},
			})
			if attempts != tt.wantAttempts {
				t.Fatalf("attempts = %d, want %d (err = %v)", attempts, tt.wantAttempts, err)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Do() error = %v, want success", err)
				}
				return
			}
			info, ok := llm.RequestErrorInfoFromError(err)
			if !ok || info.Retryable || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("RequestErrorInfo = %+v, %v; want terminal %q (err = %v)", info, ok, tt.wantErr, err)
			}
		})
	}
}

func TestServiceDoTerminalErrorIgnoresEarlierStreamFailureMetadata(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts > 1 {
			http.Error(w, `{"error":{"message":"bad request","type":"invalid_request_error"}}`, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()

	httpc := &http.Client{Transport: &llmhttp.Transport{Base: http.DefaultTransport, IdleTimeout: 100 * time.Millisecond}}
	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, HTTPC: httpc, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if attempts < 2 || err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Fatalf("attempts = %d, err = %v; want a 400 after an idle-stall retry", attempts, err)
	}
	info, ok := llm.RequestErrorInfoFromError(err)
	if !ok || info.Retryable || info.IdleStallDuration != 0 {
		t.Fatalf("RequestErrorInfo = %+v, %v; want the terminal 400 to be authoritative", info, ok)
	}
}

func TestServiceDoRejectsInvalidBaseURL(t *testing.T) {
	for _, baseURL := range []string{"http://[::1", "localhost:8000/v1", "https:///v1"} {
		t.Run(baseURL, func(t *testing.T) {
			svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: baseURL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
			_, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
				OnStream: func(llm.StreamDelta) {},
				OnRetry:  func(event llm.RetryEvent) { t.Errorf("unexpected retry: %+v", event) },
			})
			info, ok := llm.RequestErrorInfoFromError(err)
			if err == nil || !ok || info.Retryable {
				t.Fatalf("Do() error = %v with info %+v, %v; want a terminal invalid base URL error", err, info, ok)
			}
		})
	}
}

func TestServiceDoMalformedChunkAfterTransportRetryIsTerminal(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		first := attempts == 1 // read before writing; see the race note below
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		// The race detector orders handlers only through the write above, so
		// reading attempts here would race with the next attempt's increment.
		if first {
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, "data: {broken}\n\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if attempts != 2 || err == nil {
		t.Fatalf("attempts = %d, err = %v; want a malformed chunk after one transport retry", attempts, err)
	}
	// The earlier attempt's "unexpected EOF" text must not make the
	// malformed chunk look like a retryable transport failure.
	info, ok := llm.RequestErrorInfoFromError(err)
	if !ok || info.Retryable {
		t.Fatalf("RequestErrorInfo = %+v, %v; want terminal (err = %v)", info, ok, err)
	}
}

func TestServiceDoCancellationKeepsContextError(t *testing.T) {
	arrived := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the client hanging up
		close(arrived)
		<-r.Context().Done()
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-arrived; cancel() }()
	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(ctx, &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
		OnRetry:  func(event llm.RetryEvent) { t.Errorf("unexpected retry: %+v", event) },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Do() error = %v, want context.Canceled", err)
	}
}

func TestServiceDoRejectsInvalidHeaderValues(t *testing.T) {
	for name, svc := range map[string]*Service{
		"api key": {APIKey: "test-key\n"},
		"org":     {APIKey: "test-key", Org: "org\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			svc.Model, svc.ModelURL, svc.Backoff = modelForTest("test"), "http://127.0.0.1:1", []time.Duration{0}
			_, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
				OnStream: func(llm.StreamDelta) {},
				OnRetry:  func(event llm.RetryEvent) { t.Errorf("unexpected retry: %+v", event) },
			})
			info, ok := llm.RequestErrorInfoFromError(err)
			if err == nil || !ok || info.Retryable {
				t.Fatalf("Do() error = %v with info %+v, %v; want a terminal invalid header error", err, info, ok)
			}
		})
	}
}

func TestServiceDoNonStreamingTruncatedBodyStaysRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "1000")
		fmt.Fprint(w, `{"id":"chatcmpl-truncated","choices":[`)
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
	})
	if err == nil {
		t.Fatal("Do() error = nil, want truncated body error")
	}
	if info, ok := llm.RequestErrorInfoFromError(err); ok && !info.Retryable {
		t.Fatalf("RequestErrorInfo = %+v; a severed non-streaming body must not be marked terminal (err = %v)", info, err)
	}
}

func TestServiceDoDoesNotRetryNonEventStreamResponse(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>Please sign in</body></html>\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, ProviderName: "fireworks", Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if attempts != 1 || err == nil || !strings.Contains(err.Error(), "text/html") {
		t.Fatalf("attempts = %d, err = %v; want one attempt naming the content type", attempts, err)
	}
}

func TestFromLLMContentRepeatedToolInputNames(t *testing.T) {
	_, calls := fromLLMContent(llm.Content{
		Type: llm.ContentTypeToolUse, ID: "t", ToolName: "bash",
		ToolInput: json.RawMessage(`{"a":1,"a":2}`),
	})
	if len(calls) != 1 || calls[0].Function.Arguments != `{"a":2}` {
		t.Fatalf("tool calls %+v", calls)
	}
}

// Mistral reasoning models send content as a list of typed chunks instead of
// a string, switching back to strings mid-stream.
func TestServiceDoStreamsMistralContentChunks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"The user "}]}]}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"said hi."}],"closed":true},{"type":"text","text":"Hel"}]}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":[{"type":"reference","reference_ids":[1]},{"type":"text","text":""},{"type":"text","text":"lo"}]}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":[]}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":" there","tool_calls":[{"index":0,"id":"call_0","type":"function","function":{"name":"ping","arguments":"{}"}}]}}]}`,
			`{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"delta":{"content":null},"finish_reason":"tool_calls"}]}`,
		}
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	var deltas []llm.StreamDelta
	svc := &Service{APIKey: "test-key", Model: modelForTest("mistral-5-flash"), ModelURL: server.URL}
	resp, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(d llm.StreamDelta) { deltas = append(deltas, d) },
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	wantDeltas := []llm.StreamDelta{
		{Type: "thinking", Text: "The user ", Index: 0},
		{Type: "thinking", Text: "said hi.", Index: 0},
		{Type: "text", Text: "Hel", Index: 1},
		{Type: "text", Text: "lo", Index: 1},
		{Type: "text", Text: " there", Index: 1},
	}
	if !reflect.DeepEqual(deltas, wantDeltas) {
		t.Fatalf("deltas = %#v, want %#v", deltas, wantDeltas)
	}
	if len(resp.Content) != 3 ||
		resp.Content[0].Thinking != "The user said hi." ||
		resp.Content[1].Text != "Hello there" ||
		resp.Content[2].ToolName != "ping" {
		t.Fatalf("content = %#v", resp.Content)
	}
}

func TestServiceDoRejectsMalformedStreamContent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":{"type":"text","text":"x"}},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("test"), ModelURL: server.URL, Backoff: []time.Duration{0}}
	_, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
		OnStream: func(llm.StreamDelta) {},
	})
	if err == nil {
		t.Fatal("Do() error = nil, want error for object content")
	}
}

func TestServiceDoNonStreamingMistralContentChunks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"m","model":"mistral-5-flash","choices":[{"index":0,"message":{"role":"assistant","content":[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},{"type":"text","text":"Hel"},{"type":"text","text":"lo"}]},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()

	svc := &Service{APIKey: "test-key", Model: modelForTest("mistral-5-flash"), ModelURL: server.URL}
	resp, err := svc.Do(t.Context(), &llm.Request{
		Messages: []llm.Message{{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeText, Text: "hi"}}}},
	})
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	if len(resp.Content) != 1 || resp.Content[0].Type != llm.ContentTypeText || resp.Content[0].Text != "Hello" {
		t.Fatalf("content = %#v", resp.Content)
	}
}
