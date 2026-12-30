package oai

import (
	"strings"

	"github.com/sashabaranov/go-openai"
	"shelley.exe.dev/models/modelsdev"
)

// ReasoningReplay controls whether and how prior assistant reasoning is sent
// back to OpenAI-compatible APIs during tool loops.
type ReasoningReplay string

const (
	ReasoningReplayAuto           ReasoningReplay = "auto"
	ReasoningReplayNone           ReasoningReplay = "none"
	ReasoningReplayContent        ReasoningReplay = "reasoning_content"
	ReasoningReplayThinkingChunks ReasoningReplay = "thinking_chunks"
)

// ResolveReasoningReplay resolves auto from models.dev while preserving
// explicit none. The zero value is auto for service configuration.
func ResolveReasoningReplay(endpoint, modelName string, configured ReasoningReplay) ReasoningReplay {
	switch configured {
	case "", ReasoningReplayAuto:
		if isMistral(endpoint, modelName) {
			if caps, found := modelsdev.LookupReasoningCapabilities(endpoint, modelName); found {
				if !caps.Supported {
					return ""
				}
				return ReasoningReplayThinkingChunks
			}
			if pm, found := modelsdev.LookupProviderModel(endpoint, modelName); found && !pm.Reasoning.Supported {
				return ""
			}
			return ReasoningReplayThinkingChunks
		}
		field, found := modelsdev.LookupInterleavedReasoningField(endpoint, modelName)
		if field == string(ReasoningReplayContent) {
			return ReasoningReplayContent
		}
		if found {
			return ReasoningReplayNone
		}
		if !endpointHostMatches(endpoint, "openrouter.ai", "openrouter.int.exe.xyz") && isDeepSeekModelName(modelName) {
			_, known := modelsdev.LookupReasoningCapabilities(endpoint, modelName)
			if !known {
				_, known = modelsdev.LookupProviderModel(endpoint, modelName)
			}
			if !known {
				return ReasoningReplayContent
			}
		}
		return ""
	case ReasoningReplayNone, ReasoningReplayContent, ReasoningReplayThinkingChunks:
		return configured
	default:
		return ReasoningReplayNone
	}
}

// reasoningPolicy applies only to the outgoing copy, after origin filtering.
//
// Route          Real reasoning                 Missing tool reasoning
// Fireworks      Follow the replay setting      Omit, including stored blanks
// DeepSeek       Replay unknown models in auto  Empty string, even with replay disabled
// Mistral        Replay as content chunks       Omit (reasoning_content is rejected)
// Other          Follow the replay setting      Empty string when replay is enabled
type reasoningPolicy struct {
	replay           bool
	thinkingChunks   bool
	omitBlank        bool
	requireToolField bool
}

func resolveReasoningPolicy(provider, endpoint, model string, configured ReasoningReplay) reasoningPolicy {
	mode := ResolveReasoningReplay(endpoint, model, configured)
	if mode == ReasoningReplayThinkingChunks {
		return reasoningPolicy{thinkingChunks: true}
	}
	deepSeek := isDeepSeekBaseURL(endpoint)
	replay := mode == ReasoningReplayContent || deepSeek && mode == ""
	requireToolField := deepSeek || configured == ReasoningReplayContent
	if !requireToolField && replay {
		field, _ := modelsdev.LookupInterleavedReasoningField(endpoint, model)
		requireToolField = field == string(ReasoningReplayContent)
	}
	return reasoningPolicy{
		replay:           replay,
		omitBlank:        isFireworks(provider, endpoint, model),
		requireToolField: requireToolField,
	}
}

func (p reasoningPolicy) content(m openai.ChatCompletionMessage) *string {
	if !p.replay {
		m.ReasoningContent = ""
	}
	if m.Role == "assistant" {
		if p.omitBlank && strings.TrimSpace(m.ReasoningContent) == "" {
			return nil
		}
		if p.requireToolField && len(m.ToolCalls) > 0 {
			return &m.ReasoningContent
		}
	}
	if m.ReasoningContent == "" {
		return nil
	}
	return &m.ReasoningContent
}

func isDeepSeekBaseURL(endpoint string) bool {
	return endpointHostMatches(endpoint, "deepseek.com")
}

func isDeepSeekModelName(model string) bool {
	return strings.Contains(strings.ToLower(model), "deepseek")
}

// Fireworks routes may use a gateway URL or a custom OpenAI-compatible service.
func isFireworks(provider, endpoint, model string) bool {
	return provider == "fireworks" || endpointHostMatches(endpoint, "fireworks.ai") ||
		strings.HasPrefix(model, "accounts/fireworks/models/") ||
		strings.HasPrefix(model, "fireworks/")
}

// isMistral reports whether endpoint/model speaks Mistral's Chat Completions
// API, where thinking is carried as typed content chunks rather than
// reasoning_content. OpenRouter normalizes Mistral models to its own format.
func isMistral(endpoint, model string) bool {
	if endpointHostMatches(endpoint, "openrouter.ai", "openrouter.int.exe.xyz") {
		return false
	}
	return endpointHostMatches(endpoint, "mistral.ai", "mistral.int.exe.xyz") ||
		strings.HasPrefix(strings.ToLower(model), "mistral/")
}
