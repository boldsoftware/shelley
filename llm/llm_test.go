package llm

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// mockService implements Service interface for testing
type mockService struct {
	maxImageDimension int
}

func (m *mockService) Do(ctx context.Context, req *Request) (*Response, error) {
	return &Response{}, nil
}

func (m *mockService) Provider() string { return "" }

func (m *mockService) MaxImageDimension() int {
	return m.maxImageDimension
}

func (m *mockService) MaxImageBytes() int {
	return 0
}

func TestMustSchema(t *testing.T) {
	tests := []struct {
		name        string
		schema      string
		expectPanic bool
	}{
		{
			name:        "valid schema",
			schema:      `{"type": "object", "properties": {}}`,
			expectPanic: false,
		},
		{
			name:        "valid schema with properties",
			schema:      `{"type": "object", "properties": {"name": {"type": "string"}}}`,
			expectPanic: false,
		},
		{
			name:        "invalid json",
			schema:      `{"type": "object", "properties": }`,
			expectPanic: true,
		},
		{
			name:        "missing type",
			schema:      `{"properties": {}}`,
			expectPanic: true,
		},
		{
			name:        "wrong type",
			schema:      `{"type": "string", "properties": {}}`,
			expectPanic: true,
		},
		{
			name:        "missing properties",
			schema:      `{"type": "object"}`,
			expectPanic: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.expectPanic {
				defer func() {
					if r := recover(); r == nil {
						t.Errorf("Expected panic for schema: %s", tt.schema)
					}
				}()
			}
			result := MustSchema(tt.schema)
			if !tt.expectPanic {
				if string(result) != tt.schema {
					t.Errorf("MustSchema() = %s, want %s", string(result), tt.schema)
				}
			}
		})
	}
}

func TestRunJSON(t *testing.T) {
	type request struct {
		Name string `json:"name"`
	}

	var gotCtx context.Context
	var gotReq request
	run := RunJSON(func(ctx context.Context, req request) ToolOut {
		gotCtx = ctx
		gotReq = req
		return ToolOut{LLMContent: TextContent("hello " + req.Name)}
	})

	ctx := context.WithValue(t.Context(), struct{}{}, "ctx-value")
	out := run(ctx, json.RawMessage(`{"name":"Ada"}`))
	if out.Error != nil {
		t.Fatalf("RunJSON returned error: %v", out.Error)
	}
	if gotCtx != ctx {
		t.Fatal("RunJSON did not pass through context")
	}
	if gotReq.Name != "Ada" {
		t.Fatalf("RunJSON decoded request %+v, want name Ada", gotReq)
	}
	if len(out.LLMContent) != 1 || out.LLMContent[0].Text != "hello Ada" {
		t.Fatalf("RunJSON output = %+v", out.LLMContent)
	}
}

func TestRunJSONInvalidJSON(t *testing.T) {
	type request struct {
		Name string `json:"name"`
	}

	called := false
	run := RunJSON(func(ctx context.Context, req request) ToolOut {
		called = true
		return ToolOut{}
	})

	out := run(t.Context(), json.RawMessage(`{"name":123}`))
	if out.Error == nil {
		t.Fatal("RunJSON returned nil error for invalid input")
	}
	if called {
		t.Fatal("RunJSON called handler after invalid input")
	}
}

func TestUsageAdd(t *testing.T) {
	u1 := Usage{
		InputTokens:              100,
		CacheCreationInputTokens: 50,
		CacheReadInputTokens:     25,
		OutputTokens:             200,
	}

	u2 := Usage{
		InputTokens:              150,
		CacheCreationInputTokens: 75,
		CacheReadInputTokens:     30,
		OutputTokens:             100,
	}

	u1.Add(u2)

	expected := Usage{
		InputTokens:              250, // 100 + 150
		CacheCreationInputTokens: 125, // 50 + 75
		CacheReadInputTokens:     55,  // 25 + 30
		OutputTokens:             300, // 200 + 100
	}

	if u1 != expected {
		t.Errorf("Usage.Add() resulted in %v, want %v", u1, expected)
	}
}

func TestResponseToMessage(t *testing.T) {
	tests := []struct {
		name          string
		response      Response
		wantRole      MessageRole
		wantEndOfTurn bool
		wantOrigin    *MessageOrigin
	}{
		{
			name: "tool use stop reason",
			response: Response{
				Role:       MessageRoleAssistant,
				StopReason: StopReasonToolUse,
			},
			wantRole:      MessageRoleAssistant,
			wantEndOfTurn: false,
		},
		{
			name: "end turn stop reason",
			response: Response{
				Role:       MessageRoleAssistant,
				StopReason: StopReasonEndTurn,
			},
			wantRole:      MessageRoleAssistant,
			wantEndOfTurn: true,
		},
		{
			name: "max tokens stop reason",
			response: Response{
				Role:       MessageRoleAssistant,
				StopReason: StopReasonMaxTokens,
			},
			wantRole:      MessageRoleAssistant,
			wantEndOfTurn: true,
		},
		{
			name: "origin",
			response: Response{
				Role:       MessageRoleAssistant,
				StopReason: StopReasonEndTurn,
				Origin: &MessageOrigin{
					Provider:  "anthropic",
					Transport: "anthropic-messages:https://api.anthropic.com/v1/messages",
					Model:     "claude-opus-5",
				},
			},
			wantRole:      MessageRoleAssistant,
			wantEndOfTurn: true,
			wantOrigin: &MessageOrigin{
				Provider:  "anthropic",
				Transport: "anthropic-messages:https://api.anthropic.com/v1/messages",
				Model:     "claude-opus-5",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message := tt.response.ToMessage()

			if message.Role != tt.wantRole {
				t.Errorf("ToMessage().Role = %v, want %v", message.Role, tt.wantRole)
			}

			if message.EndOfTurn != tt.wantEndOfTurn {
				t.Errorf("ToMessage().EndOfTurn = %v, want %v", message.EndOfTurn, tt.wantEndOfTurn)
			}

			if !reflect.DeepEqual(message.Origin, tt.wantOrigin) {
				t.Errorf("ToMessage().Origin = %+v, want %+v", message.Origin, tt.wantOrigin)
			}
		})
	}
}

func TestIsServerSideContentType(t *testing.T) {
	serverSide := []ContentType{
		ContentTypeServerToolUse,
		ContentTypeWebSearchToolResult,
		ContentTypeWebSearchResult,
	}
	for _, ct := range serverSide {
		if !IsServerSideContentType(ct) {
			t.Errorf("IsServerSideContentType(%v) = false, want true", ct)
		}
	}

	notServerSide := []ContentType{
		ContentTypeText,
		ContentTypeToolUse,
		ContentTypeToolResult,
		ContentTypeThinking,
		ContentTypeRedactedThinking,
	}
	for _, ct := range notServerSide {
		if IsServerSideContentType(ct) {
			t.Errorf("IsServerSideContentType(%v) = true, want false", ct)
		}
	}
}

// TestContentCallerCitationsOmitEmpty pins the wire-format-safety contract of
// llm.Content.Caller and llm.Content.Citations.
//
// These fields are persisted to the messages table as part of llm_data JSON
// and later reloaded to be sent back to the LLM. Without `omitempty`, a nil
// json.RawMessage marshals to the JSON token `null`, which on reload
// unmarshals back to []byte("null") (not nil). We would then forward
// `"caller": null` to Anthropic, which the API rejects with
//
//	server_tool_use.caller: Input should be an object
//
// and the bad block sits in conversation history forever, wedging every
// retry. With omitempty, nil values are dropped on marshal and never come
// back to bite us.
func TestContentCallerCitationsOmitEmpty(t *testing.T) {
	original := Content{
		Type:     ContentTypeServerToolUse,
		ID:       "srvtoolu_x",
		ToolName: "web_search",
	}
	b, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); strings.Contains(s, `"Caller"`) || strings.Contains(s, `"Citations"`) {
		t.Fatalf("nil Caller/Citations must not appear in marshaled JSON; got: %s", s)
	}
	var reloaded Content
	if err := json.Unmarshal(b, &reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.Caller != nil {
		t.Errorf("reloaded Caller = %q, want nil", reloaded.Caller)
	}
	if reloaded.Citations != nil {
		t.Errorf("reloaded Citations = %q, want nil", reloaded.Citations)
	}
}

func (m *mockService) SupportsImages() bool { return true }

func TestClampThinkingLevel(t *testing.T) {
	tests := []struct {
		name      string
		level     ThinkingLevel
		supported []ThinkingLevel
		want      ThinkingLevel
	}{
		{name: "supported unchanged", level: ThinkingLevelHigh, supported: []ThinkingLevel{ThinkingLevelLow, ThinkingLevelHigh}, want: ThinkingLevelHigh},
		{name: "unknown levels unchanged", level: ThinkingLevelMax, want: ThinkingLevelMax},
		{name: "max rounds down", level: ThinkingLevelMax, supported: []ThinkingLevel{ThinkingLevelOff, ThinkingLevelHigh, ThinkingLevelXHigh}, want: ThinkingLevelXHigh},
		{name: "tie rounds lower", level: ThinkingLevelXHigh, supported: []ThinkingLevel{ThinkingLevelHigh, ThinkingLevelMax}, want: ThinkingLevelHigh},
		{name: "non-off never rounds to off", level: ThinkingLevelMinimal, supported: []ThinkingLevel{ThinkingLevelOff, ThinkingLevelLow}, want: ThinkingLevelLow},
		{name: "unsupported off uses lowest tier", level: ThinkingLevelOff, supported: []ThinkingLevel{ThinkingLevelLow, ThinkingLevelHigh}, want: ThinkingLevelLow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ClampThinkingLevel(tt.level, tt.supported); got != tt.want {
				t.Fatalf("ClampThinkingLevel(%s) = %s, want %s", tt.level, got, tt.want)
			}
		})
	}
}

type profiledService struct{ mockService }

func (profiledService) PatchProfile() string { return "codex_apply_patch" }

func TestPatchProfile(t *testing.T) {
	if got := PatchProfile(&mockService{}); got != "nested" {
		t.Fatalf("plain service profile = %q, want nested", got)
	}
	if got := PatchProfile(&profiledService{}); got != "codex_apply_patch" {
		t.Fatalf("profiled service profile = %q, want codex_apply_patch", got)
	}
}

func TestModelPatchProfile(t *testing.T) {
	for _, tt := range []struct{ model, want string }{
		{"glm", "simple"},
		{"glm-5.3-fireworks", "simple"},
		{"accounts/fireworks/models/glm-5p3-flash", "simple"},
		{"z-ai/GLM-5.3", "simple"},
		{"deepseek", "apply_patch_json"},
		{"deepseek-v4", "apply_patch_json"},
		{"deepseek-v4.1-flash-1214-fireworks", "apply_patch_json"},
		{"accounts/fireworks/models/deepseek-v4p1-flash-1214", "apply_patch_json"},
		{"crawdesk/DeepSeek-V4.1-Flash-1214-MLX-Serve-Lossless", "apply_patch_json"},
		{"", "nested"},
		{"claude-sonnet-4-6", "nested"},
		{"gpt-6-sol", "nested"},
		{"gemini-3-pro", "nested"},
		{"glmish", "nested"},
		{"not-glm-5", "nested"},
		{"glm/other-model", "nested"},
		{"deepseekish", "nested"},
		{"not-deepseek-v4", "nested"},
		{"deepseek/other-model", "nested"},
	} {
		t.Run(tt.model, func(t *testing.T) {
			if got := ModelPatchProfile(tt.model); got != tt.want {
				t.Fatalf("profile = %q, want %q", got, tt.want)
			}
		})
	}
}
