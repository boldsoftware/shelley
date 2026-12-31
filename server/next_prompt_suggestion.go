package server

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/llmhttp"
	"shelley.exe.dev/models"
)

//go:embed next_prompt_suggestion_prompt.txt
var nextPromptSuggestionPrompt string

//go:embed awaiting_user_prompt.txt
var awaitingUserPrompt string

const (
	nextPromptSuggestionPurpose  = "next_prompt_suggestion"
	dictationVocabularyPurpose   = "dictation_vocabulary"
	awaitingUserPurpose          = "awaiting_user"
	nextPromptSuggestionMaxRunes = 240
	nextPromptQuickRepliesMax    = 4
	nextPromptQuickReplyMaxRunes = 24

	// turnEndAttempts is how many times a turn-end request is made, at
	// most, while its replies bring no verdict on what the conversation
	// awaits.
	turnEndAttempts = 3
)

// turnEndAsk is what a turn-end request asks for.
type turnEndAsk struct {
	awaitingUser, suggestion, vocabulary bool
	// rename, if set, offers the conversation a new name.
	rename *renameOffer
}

// purpose is the usage purpose of a request that asks for ask.
func (ask turnEndAsk) purpose() string {
	switch {
	case ask.suggestion:
		return nextPromptSuggestionPurpose
	case ask.awaitingUser:
		return awaitingUserPurpose
	case ask.vocabulary:
		return dictationVocabularyPurpose
	default:
		return autoRenamePurpose
	}
}

// turnEndPrompt asks for what ask asks for, as one JSON object.
func turnEndPrompt(ask turnEndAsk) string {
	var fields, sections []string
	if ask.awaitingUser {
		fields = append(fields, `"awaiting_user": true or false`)
		sections = append(sections, awaitingUserPrompt)
	}
	if ask.suggestion {
		fields = append(fields, `"suggestion": "<text>" or null, "quick_replies": ["<reply>", ...]`)
		sections = append(sections, nextPromptSuggestionPrompt)
	}
	if ask.vocabulary {
		fields = append(fields, `"vocabulary": [{"heard": "<text>", "meant": "<term>"}, ...]`)
		sections = append(sections, dictationVocabularyPrompt)
	}
	if ask.rename != nil {
		fields = append(fields, `"rename": null or {"name": "<slug>", "reason": "<text>"}`)
		sections = append(sections, ask.rename.prompt())
	}
	return "<turn_end_request>\n" +
		"This is not a task to work on: do not call any tools, and answer immediately, without extended thinking. Your whole reply is the one JSON object described below.\n\n" +
		"This request was added automatically; the user didn't write it.\n\n" +
		"Reply with only this JSON: {" + strings.Join(fields, ", ") + "}\n\n" +
		strings.Join(sections, "\n") +
		"</turn_end_request>"
}

// requestAfterTurnLocked asks the model, in the background, about the turn
// that ended at endSeq: whether the conversation is now waiting on the user,
// what the user will type next, which terms the transcription of the turn's
// dictation got wrong, and whether to rename the conversation, whichever are
// on and apply.
// Except for a standalone awaiting judgment, the request is the next
// turn's would-be prefix, the turn's last request and
// what followed it, plus the prompt, so the provider's prompt cache covers
// nearly all of it. Idle work cancellation stops it. It reports whether it
// asked: if so, it tells the server the verdict on awaiting the user, or that
// there is none, when the request is over. The caller holds mu.
func (cm *ConversationManager) requestAfterTurnLocked(endSeq int64) bool {
	tail := cm.cacheWarmTail
	// Providers reject empty messages, and an empty reply leaves nothing to
	// follow up on anyway.
	if cm.cacheWarmRequest == nil || len(tail) == 0 || slices.ContainsFunc(tail, func(m llm.Message) bool { return len(m.Content) == 0 }) {
		return false
	}
	req := *cm.cacheWarmRequest
	req.Messages = slices.Concat(req.Messages, tail)
	service := cm.cacheWarmService
	modelID := cm.cacheWarmModelID
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	cm.cancelSuggestion = cancel
	go func() {
		defer cancel()
		awaiting, err := cm.requestAfterTurn(ctx, endSeq, modelID, service, &req)
		if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
			cm.logger.Warn("turn-end request failed", "error", err)
		}
		cm.server.turnEndJudged(cm.conversationID, endSeq, awaiting)
	}()
	return true
}

// requestAfterTurn returns the model's verdict on what the conversation
// awaits, once recorded; "" if it wasn't asked or didn't say.
func (cm *ConversationManager) requestAfterTurn(ctx context.Context, endSeq int64, modelID string, service llm.Service, req *llm.Request) (string, error) {
	s := cm.server
	var ask turnEndAsk
	var err error
	if ask.awaitingUser, err = s.flagOn(ctx, FlagAwaitingUser); err != nil {
		cm.logger.Warn("Not asking whether the conversation awaits the user", "error", err)
	}
	if ask.suggestion, err = cm.wantNextPromptSuggestion(ctx); err != nil {
		cm.logger.Warn("Not suggesting a next prompt", "error", err)
	}
	// Learned terms help only this server's transcriptions.
	var dictated []string
	if on, err := s.flagOn(ctx, FlagDictationVocabulary); err != nil {
		cm.logger.Warn("Not learning dictation vocabulary", "error", err)
	} else if on && s.transcriber.Available() == nil {
		if dictated, err = s.turnDictation(ctx, cm.conversationID, endSeq); err != nil {
			cm.logger.Warn("Not learning dictation vocabulary", "error", err)
		}
	}
	ask.vocabulary = len(dictated) > 0
	if ask.rename, err = s.autoRenameOffer(ctx, cm.conversationID, endSeq); err != nil {
		cm.logger.Warn("Not offering a rename", "error", err)
	}
	if !ask.awaitingUser {
		// Nothing for the turn end's notifications to wait for.
		s.turnEndJudged(cm.conversationID, endSeq, "")
	}
	if ask == (turnEndAsk{}) {
		return "", nil
	}
	history := req.Messages
	parse := parseAwaiting
	registry, native := s.llmManager.(*models.Manager)
	if native && !s.predictableOnly && ask == (turnEndAsk{awaitingUser: true}) {
		recent, older, err := s.awaitingWork(ctx, cm.conversationID)
		if err != nil {
			return "", err
		}
		service, err = registry.GetWorkhorseServiceNoFallback(modelID)
		if err != nil {
			return "", err
		}
		req = awaitingRequest(history, recent, older)
		req.ThinkingLevel = models.WorkhorseThinkingLevel(service)
		parse = parseWorkhorseVerdict
	} else {
		req.Messages = append(history, llm.UserStringMessage(turnEndPrompt(ask)))
	}

	purpose := ask.purpose()
	ctx = llmhttp.WithConversationID(llm.WithPurpose(ctx, purpose), cm.conversationID)
	// Without a verdict the conversation is judged by what is running, so
	// a reply that brings none (an empty one, mostly) is worth asking for
	// again. Requests that fail are the provider's to retry.
	var reply db.TurnEndReply
	var resp *llm.Response
	var noVerdict error
	for attempt := 1; ; attempt++ {
		r, err := service.Do(ctx, req)
		if err != nil && resp == nil {
			return "", err
		}
		if err != nil {
			// What the replies so far cost and said still counts.
			noVerdict = err
			break
		}
		resp = r
		reply.Usage = append(reply.Usage, llm.PurposedUsage{Purpose: purpose, Usage: r.UsageWithMeta()})
		if !ask.awaitingUser {
			break
		}
		reply.Awaiting, noVerdict = parse(r)
		if noVerdict == nil || attempt == turnEndAttempts || ctx.Err() != nil {
			break
		}
	}
	if noVerdict != nil && ctx.Err() == nil {
		cm.logger.Warn("no verdict on whether the conversation awaits the user", "error", noVerdict, "requests", len(reply.Usage))
	}
	// Record what was spent, and the verdict on this turn, even if the
	// conversation moved on meanwhile.
	if ask.suggestion {
		text, quickReplies, err := parseNextPromptSuggestion(resp)
		if err != nil {
			cm.logger.Warn("unusable next prompt suggestion", "error", err)
		}
		reply.Suggestion = &db.NextPromptSuggestion{Text: text, QuickReplies: quickReplies}
	}
	marker, err := s.db.RecordTurnEndReply(context.WithoutCancel(ctx), cm.conversationID, endSeq, reply)
	if err != nil {
		return "", err
	}
	s.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID, *marker)
	if ask.vocabulary {
		cm.learnDictationVocabulary(resp, dictated, req.System, history)
	}
	if ask.rename != nil {
		// New activity cancels ctx, and the rename with it.
		if err := cm.autoRename(ctx, ask.rename, endSeq, resp); err != nil && ctx.Err() == nil {
			cm.logger.Warn("unusable rename", "error", err)
		}
	}
	return reply.Awaiting, nil
}

// parseAwaiting returns what the conversation awaits by the awaiting_user
// field of resp's JSON reply: db.AwaitingUser or db.AwaitingWork.
func parseAwaiting(resp *llm.Response) (string, error) {
	var reply struct {
		AwaitingUser *bool `json:"awaiting_user"`
	}
	if err := json.Unmarshal([]byte(unfence(llm.FirstText(resp))), &reply); err != nil {
		return "", fmt.Errorf("decode %q: %w", llm.FirstText(resp), err)
	}
	switch {
	case reply.AwaitingUser == nil:
		return "", fmt.Errorf("no awaiting_user in %q", llm.FirstText(resp))
	case *reply.AwaitingUser:
		return db.AwaitingUser, nil
	}
	return db.AwaitingWork, nil
}

// wantNextPromptSuggestion reports whether the composer would show a
// suggestion after this turn: the user answers channel conversations, and
// texted messages, in their chat, and other work will start another turn
// first.
func (cm *ConversationManager) wantNextPromptSuggestion(ctx context.Context) (bool, error) {
	s := cm.server
	if on, err := s.flagOn(ctx, FlagNextPromptSuggestions); err != nil || !on {
		return false, err
	}
	conversation, err := s.db.GetConversationByID(ctx, cm.conversationID)
	if err != nil || conversation.ExternalConversationID != nil {
		return false, err
	}
	if texted, err := s.db.LatestUserExternalMessageID(ctx, cm.conversationID); err != nil || texted != "" {
		return false, err
	}
	return s.conversationQuiet(ctx, conversation)
}

// parseNextPromptSuggestion returns the suggested message, or "" when the
// model had none, and its quick replies. A reply that breaks the requested
// format is an error, though a code fence around the JSON is fine. So is an
// unusable suggestion, but then the quick replies are still returned. They
// are kept up to the first unusable one, and at most four.
func parseNextPromptSuggestion(resp *llm.Response) (string, []string, error) {
	var reply struct {
		Suggestion   *string         `json:"suggestion"`
		QuickReplies json.RawMessage `json:"quick_replies"`
	}
	if err := json.Unmarshal([]byte(unfence(llm.FirstText(resp))), &reply); err != nil {
		types := make([]string, len(resp.Content))
		for i, c := range resp.Content {
			types[i] = c.Type.String()
		}
		return "", nil, fmt.Errorf("decode %q (stop reason %v, content %v): %w", llm.FirstText(resp), resp.StopReason, types, err)
	}
	// A malformed list costs only the quick replies, not the suggestion.
	var items []any
	_ = json.Unmarshal(reply.QuickReplies, &items)
	var quickReplies []string
	for _, r := range items {
		if len(quickReplies) == nextPromptQuickRepliesMax {
			break
		}
		text, _ := r.(string)
		text = strings.TrimSpace(text)
		// A tap sends the reply as typed, so it must not run a command.
		if text == "" || !oneLine(text, nextPromptQuickReplyMaxRunes) || strings.ContainsAny(text[:1], "/!") {
			break
		}
		if !slices.ContainsFunc(quickReplies, func(q string) bool { return strings.EqualFold(q, text) }) {
			quickReplies = append(quickReplies, text)
		}
	}
	if reply.Suggestion == nil {
		return "", quickReplies, nil
	}
	text := strings.TrimSpace(*reply.Suggestion)
	if !oneLine(text, nextPromptSuggestionMaxRunes) {
		return "", quickReplies, fmt.Errorf("not one line of at most %d characters: %q", nextPromptSuggestionMaxRunes, text)
	}
	return text, quickReplies, nil
}

// unfence returns text without a Markdown code fence wrapped around all of
// it, which some models add to JSON despite being asked not to: any run of
// three or more backticks or tildes, an optional language tag, and the same
// run closing it, on separate lines or not.
func unfence(text string) string {
	text = strings.TrimSpace(text)
	fence := text[:len(text)-len(strings.TrimLeft(text, "`"))]
	if fence == "" {
		fence = text[:len(text)-len(strings.TrimLeft(text, "~"))]
	}
	if len(fence) < 3 || len(text) < 2*len(fence) || !strings.HasSuffix(text, fence) {
		return text
	}
	body := text[len(fence) : len(text)-len(fence)]
	tag, rest, ok := strings.Cut(body, "{")
	if !ok || len(strings.Fields(tag)) > 1 {
		return text
	}
	return strings.TrimSpace("{" + rest)
}

// oneLine reports whether text is one line of at most maxRunes characters.
func oneLine(text string, maxRunes int) bool {
	lineBreak := func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Zl, unicode.Zp) }
	return utf8.RuneCountInString(text) <= maxRunes && !strings.ContainsFunc(text, lineBreak)
}
