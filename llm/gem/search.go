package gem

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"unicode/utf16"
	"unicode/utf8"

	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/gem/gemini"
)

type groundingCitation struct {
	EndUTF16  int    `json:"end_utf16"`
	Type      string `json:"type"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	CitedText string `json:"cited_text"`
}

func convertSearchResponse(res *gemini.Response) ([]llm.Content, error) {
	if len(res.Candidates) == 0 {
		return convertGeminiResponseToContent(res), nil
	}
	candidate := res.Candidates[0]
	var content []llm.Content
	var answerParts []int
	partTargets := make([]int, len(candidate.Content.Parts))
	toolSuggestions := map[string]bool{}
	for i, part := range candidate.Content.Parts {
		partTargets[i] = len(content)
		if part.ToolCall == nil && part.ToolResponse == nil {
			if part.IsText() && !part.Thought && part.Text != "" {
				answerParts = append(answerParts, i)
			}
			one := &gemini.Response{Candidates: []gemini.Candidate{{Content: gemini.Content{Parts: []gemini.Part{part}}}}}
			content = append(content, convertGeminiResponseToContent(one)...)
			continue
		}
		opaque, err := json.Marshal(part)
		if err != nil {
			return nil, fmt.Errorf("marshal Gemini server tool: %w", err)
		}
		c := llm.Content{ToolName: "web_search", GeminiServerTool: opaque}
		if part.ToolCall != nil {
			if part.ToolCall.ToolType != "GOOGLE_SEARCH_WEB" {
				return nil, fmt.Errorf("unsupported Gemini server tool %q", part.ToolCall.ToolType)
			}
			c.Type = llm.ContentTypeServerToolUse
			c.ID = part.ToolCall.ID
			c.ToolInput = part.ToolCall.Args
		} else {
			if part.ToolResponse.ToolType != "GOOGLE_SEARCH_WEB" {
				return nil, fmt.Errorf("unsupported Gemini server tool result %q", part.ToolResponse.ToolType)
			}
			c.Type = llm.ContentTypeWebSearchToolResult
			c.ToolUseID = part.ToolResponse.ID
			if html := part.ToolResponse.Response.SearchSuggestions; html != "" {
				c.ToolResult = []llm.Content{{Type: llm.ContentTypeText, GoogleSearchSuggestions: html}}
				toolSuggestions[html] = true
			}
		}
		content = append(content, c)
	}
	metadata := candidate.GroundingMetadata
	if metadata == nil {
		return content, nil
	}
	citations := make(map[int][]groundingCitation)
	for _, support := range metadata.GroundingSupports {
		invalid := func(reason string) { slog.Warn("skipping invalid Gemini grounding support", "reason", reason) }
		if support.Segment == nil {
			invalid("missing segment")
			continue
		}
		segment := support.Segment
		start, endIndex := segment.StartIndex, segment.EndIndex
		if start < 0 || endIndex <= start {
			invalid("invalid byte range")
			continue
		}
		matches := []int{}
		indices := answerParts
		if segment.PartIndex != nil {
			if *segment.PartIndex < 0 || *segment.PartIndex >= len(partTargets) {
				invalid(fmt.Sprintf("part index %d out of range", *segment.PartIndex))
				continue
			}
			indices = []int{*segment.PartIndex}
		} else if segment.Text == "" {
			invalid("missing part index and cited text")
			continue
		}
		for _, i := range indices {
			part := candidate.Content.Parts[i]
			if !part.IsText() || part.Thought || part.Text == "" || start > len(part.Text) ||
				endIndex > len(part.Text) || !utf8.ValidString(part.Text[start:endIndex]) {
				continue
			}
			if segment.Text != "" && part.Text[start:endIndex] != segment.Text {
				continue
			}
			matches = append(matches, i)
		}
		if len(matches) != 1 {
			invalid("byte range does not uniquely identify answer text")
			continue
		}
		i := matches[0]
		target := partTargets[i]
		text := content[target].Text
		// JavaScript string offsets count UTF-16 code units.
		end := len(utf16.Encode([]rune(text[:endIndex])))
		for _, index := range support.GroundingChunkIndices {
			if index < 0 || index >= len(metadata.GroundingChunks) {
				invalid(fmt.Sprintf("chunk index %d out of range", index))
				continue
			}
			web := metadata.GroundingChunks[index].Web
			if web == nil || web.URI == "" {
				invalid(fmt.Sprintf("chunk %d has no web source URI", index))
				continue
			}
			cited := segment.Text
			if cited == "" {
				cited = text[start:endIndex]
			}
			citations[target] = append(citations[target], groundingCitation{
				EndUTF16: end, Type: "google_grounding", URL: web.URI, Title: web.Title, CitedText: cited,
			})
		}
	}
	for target, refs := range citations {
		raw, err := json.Marshal(refs)
		if err != nil {
			return nil, fmt.Errorf("marshal Gemini grounding citations: %w", err)
		}
		content[target].Citations = raw
	}
	if entry := metadata.SearchEntryPoint; entry != nil && len(answerParts) > 0 && !toolSuggestions[entry.RenderedContent] {
		content[partTargets[answerParts[len(answerParts)-1]]].GoogleSearchSuggestions = entry.RenderedContent
	}
	return content, nil
}
