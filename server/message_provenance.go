package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

type senderRelationship string

const (
	senderRelationshipSubagent senderRelationship = "subagent"
	senderRelationshipParent   senderRelationship = "parent"
)

type senderMessageUserData struct {
	SenderConversationID string             `json:"sender_conversation_id"`
	SenderSlug           string             `json:"sender_slug"`
	SenderRelationship   senderRelationship `json:"sender_relationship"`
	// Via names the program (a timer, a watcher, CI) that sent a parent's
	// message on its behalf, through POST /api/conversation/{id}/subagent.
	Via string `json:"sender_via,omitempty"`
	// Text duplicates the final user message because the FTS trigger searches
	// user_data instead of llm_data whenever user_data is present.
	Text string `json:"Text"`
}

// liveDeliveryUserData is presentation metadata for a Live-delivered typed
// user turn. It deliberately carries no sender/channel classification.
type liveDeliveryUserData struct {
	DeliveryID string `json:"live_delivery_id"`
}

// backgroundJobUserData marks a notice that a backgrounded bash command
// finished; it is not from a human or another conversation.
type backgroundJobUserData struct {
	GitEvidence     []claudetool.GitEvidence `json:"git_evidence,omitempty"`
	BackgroundJobID string                   `json:"background_job_id"`
	CheckIn         bool                     `json:"background_job_check_in,omitempty"`
	Command         string                   `json:"command"`
	// ExitCode is absent when the job was lost.
	ExitCode *int `json:"exit_code,omitempty"`
	// Duration is the job's run time as a Go duration string, or "" when
	// the job was lost.
	Duration string `json:"duration"`
	LogPath  string `json:"log_path"`
	// Tail is the last lines of the job's output.
	Tail string `json:"tail"`
	// StoppedByUser marks a job the user stopped.
	StoppedByUser bool `json:"stopped_by_user,omitempty"`
	// Text duplicates the message for full-text search, as in
	// senderMessageUserData.
	Text string `json:"Text"`
}

// mcpNoticeUserData marks a notice that the registered MCP servers changed
// while the agent was working; it is not from a human. MCPServerChange is
// "added", "updated" or "removed".
type mcpNoticeUserData struct {
	MCPServerChange string `json:"mcp_server_change"`
	ServerName      string `json:"server_name"`
	// Text duplicates the message for full-text search, as in
	// senderMessageUserData.
	Text string `json:"Text"`
}

// interruptedSubagentUserData identifies a Shelley notice, not a child reply.
type interruptedSubagentUserData struct {
	ChildID string `json:"interrupted_subagent_id"`
	Resume  bool   `json:"resume_interrupted_subagent,omitempty"`
	Nudge   bool   `json:"subagent_work_nudge,omitempty"`
	// Error is set on the parent's notice that the child's turn ended with
	// this error before its final report.
	Error string `json:"subagent_error,omitempty"`
	Text  string `json:"Text"`
}

// automatedUserData marks a message that a program sent through the chat API:
// a timer, a watcher, a script, or a command another conversation's tools
// ran. Nobody typed it, and unlike senderMessageUserData its sender need not
// be related to the conversation.
type automatedUserData struct {
	// Source is the sender's name for itself, such as "slack-watch".
	Source string `json:"automated_source"`
	// ConversationID is the conversation whose tools ran the command, if any.
	ConversationID string `json:"automated_conversation_id,omitempty"`
	// Text duplicates the message for full-text search, as in
	// senderMessageUserData.
	Text string `json:"Text"`
}

// maxAutomatedSourceLen bounds a name that is shown in a card header.
const maxAutomatedSourceLen = 64

// cleanAutomatedSource trims a chat request's source and rejects one that
// would not read as a name.
func cleanAutomatedSource(source string) (string, error) {
	source = strings.TrimSpace(source)
	if utf8.RuneCountInString(source) > maxAutomatedSourceLen {
		return "", fmt.Errorf("source is longer than %d characters", maxAutomatedSourceLen)
	}
	for _, r := range source {
		if unicode.IsControl(r) {
			return "", errors.New("source contains a control character")
		}
	}
	return source, nil
}

// automatedUserData returns the mark for a chat message that a program sent
// and that senderUserData did not claim. Any client may name a source: the
// mark only takes away the standing of a message the user typed. Without a
// name, a message is still automated when the trusted local CLI says a
// command run by another conversation's tools sent it; that conversation's
// slug is then the source.
func (s *Server) automatedUserData(ctx context.Context, target generated.Conversation, source, senderConversationID string) (*automatedUserData, error) {
	if !provenanceEligibleConversation(target) {
		return nil, nil
	}
	data := automatedUserData{Source: source}
	if isLocalCLIRequest(ctx) && senderConversationID != "" && senderConversationID != target.ConversationID {
		var sender generated.Conversation
		err := s.db.Queries(ctx, func(q *generated.Queries) error {
			var err error
			sender, err = q.GetConversation(ctx, senderConversationID)
			return err
		})
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, fmt.Errorf("load chat sender %s: %w", senderConversationID, err)
		default:
			data.ConversationID = senderConversationID
			if data.Source == "" {
				data.Source = derefString(sender.Slug)
			}
			if data.Source == "" {
				data.Source = senderConversationID
			}
		}
	}
	if data.Source == "" {
		return nil, nil
	}
	return &data, nil
}

func provenanceEligibleConversation(conversation generated.Conversation) bool {
	return !isBtwReader(conversation) && db.ParseConversationOptions(conversation.ConversationOptions).Kind != transcriptionKind
}

// senderUserData validates CLI-supplied sender provenance against the
// conversation graph. Only the trusted local CLI may claim to be either side
// of a direct parent/managed-child relationship. (handleStartSubagent marks
// its prompt as the parent's without such a claim: it names the program that
// sent it, which any chat caller could have sent to the parent instead.)
func (s *Server) senderUserData(ctx context.Context, target generated.Conversation, senderConversationID string) (*senderMessageUserData, error) {
	if !isLocalCLIRequest(ctx) || senderConversationID == "" || senderConversationID == target.ConversationID || !provenanceEligibleConversation(target) {
		return nil, nil
	}
	var sender generated.Conversation
	err := s.db.Queries(ctx, func(q *generated.Queries) error {
		var err error
		sender, err = q.GetConversation(ctx, senderConversationID)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load chat sender %s: %w", senderConversationID, err)
	}
	if !provenanceEligibleConversation(sender) {
		return nil, nil
	}

	var relationship senderRelationship
	switch {
	case isManagedChild(sender) && sender.ParentConversationID != nil && *sender.ParentConversationID == target.ConversationID:
		relationship = senderRelationshipSubagent
	case isManagedChild(target) && target.ParentConversationID != nil && *target.ParentConversationID == senderConversationID:
		relationship = senderRelationshipParent
	default:
		return nil, nil
	}
	return &senderMessageUserData{
		SenderConversationID: senderConversationID,
		SenderSlug:           derefString(sender.Slug),
		SenderRelationship:   relationship,
	}, nil
}

func parseSenderMessageUserData(raw []byte) (senderMessageUserData, bool, error) {
	if len(raw) == 0 {
		return senderMessageUserData{}, false, nil
	}
	var data senderMessageUserData
	if err := json.Unmarshal(raw, &data); err != nil {
		return senderMessageUserData{}, false, fmt.Errorf("decode sender provenance: %w", err)
	}
	if data.SenderConversationID == "" && data.SenderSlug == "" && data.SenderRelationship == "" {
		return senderMessageUserData{}, false, nil
	}
	if data.SenderConversationID == "" ||
		(data.SenderRelationship != senderRelationshipSubagent && data.SenderRelationship != senderRelationshipParent) {
		return senderMessageUserData{}, false, fmt.Errorf("incomplete sender provenance")
	}
	return data, true, nil
}

func xmlProvenanceOpeningTag(tag string, attrs ...xml.Attr) (string, error) {
	var out bytes.Buffer
	encoder := xml.NewEncoder(&out)
	if err := encoder.EncodeToken(xml.StartElement{Name: xml.Name{Local: tag}, Attr: attrs}); err != nil {
		return "", err
	}
	if err := encoder.Flush(); err != nil {
		return "", err
	}
	return out.String(), nil
}

// Element text needs only markup delimiters escaped. Keep whitespace and quotes
// literal so code blocks and structured reports stay readable to the model.
var provenanceTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func xmlProvenanceText(text string) string {
	return provenanceTextEscaper.Replace(text)
}

// provenanceTag returns the XML element that wraps a message with the given
// user_data for the model, or "" if the message is a plain user message.
func provenanceTag(rawUserData []byte) (string, []xml.Attr, error) {
	if len(rawUserData) > 0 {
		var interrupted interruptedSubagentUserData
		if err := json.Unmarshal(rawUserData, &interrupted); err == nil && interrupted.ChildID != "" {
			if interrupted.Resume {
				return "shelley_resume_interrupted_turn", nil, nil
			}
			if interrupted.Nudge {
				return "shelley_subagent_work_nudge", nil, nil
			}
			if interrupted.Error != "" {
				return "shelley_subagent_error", []xml.Attr{{Name: xml.Name{Local: "conversation_id"}, Value: interrupted.ChildID}}, nil
			}
			return "shelley_subagent_interrupted", []xml.Attr{{Name: xml.Name{Local: "conversation_id"}, Value: interrupted.ChildID}}, nil
		}
		var job backgroundJobUserData
		if err := json.Unmarshal(rawUserData, &job); err == nil && job.BackgroundJobID != "" {
			return "background_job", []xml.Attr{{Name: xml.Name{Local: "id"}, Value: job.BackgroundJobID}}, nil
		}
		var action actionUserData
		if err := json.Unmarshal(rawUserData, &action); err == nil && action.ActionRunID != "" {
			return "project_action", []xml.Attr{{Name: xml.Name{Local: "run_id"}, Value: action.ActionRunID}}, nil
		}
		var automated automatedUserData
		if err := json.Unmarshal(rawUserData, &automated); err == nil && automated.Source != "" {
			attrs := []xml.Attr{{Name: xml.Name{Local: "source"}, Value: automated.Source}}
			if automated.ConversationID != "" {
				attrs = append(attrs, xml.Attr{Name: xml.Name{Local: "conversation_id"}, Value: automated.ConversationID})
			}
			return "automated_message", attrs, nil
		}
		var mcpN mcpNoticeUserData
		if err := json.Unmarshal(rawUserData, &mcpN); err == nil && mcpN.MCPServerChange != "" {
			return "mcp_servers_changed", []xml.Attr{
				{Name: xml.Name{Local: "server"}, Value: mcpN.ServerName},
				{Name: xml.Name{Local: "change"}, Value: mcpN.MCPServerChange},
			}, nil
		}
	}
	data, ok, err := parseSenderMessageUserData(rawUserData)
	if err != nil || !ok {
		return "", nil, err
	}
	tag := "subagent_message"
	if data.SenderRelationship == senderRelationshipParent {
		tag = "parent_message"
	}
	attrs := []xml.Attr{
		{Name: xml.Name{Local: "conversation_id"}, Value: data.SenderConversationID},
		{Name: xml.Name{Local: "slug"}, Value: data.SenderSlug},
	}
	if data.Via != "" {
		attrs = append(attrs, xml.Attr{Name: xml.Name{Local: "via"}, Value: data.Via})
	}
	return tag, attrs, nil
}

func messageWithSenderProvenance(message llm.Message, rawUserData []byte) (llm.Message, error) {
	tag, attrs, err := provenanceTag(rawUserData)
	if err != nil || tag == "" {
		return message, err
	}
	return wrapMessageForLLM(message, tag, attrs...)
}

// messageWithSequenceID shows the stable sequence ID of a typed user message
// to the LLM, without changing its persisted or UI text. For channel messages,
// the transport's own ID stays out of the prompt and is resolved on reply. A
// Slack event keeps its own tag, which takes the sequence ID.
func messageWithSequenceID(message llm.Message, externalID string, sequenceID int64) (llm.Message, error) {
	attrs := []xml.Attr{{Name: xml.Name{Local: "sequence_id"}, Value: strconv.FormatInt(sequenceID, 10)}}
	if externalID == "" {
		return wrapMessageForLLM(message, "user_message", attrs...)
	}
	if len(message.Content) == 1 && message.Content[0].Type == llm.ContentTypeText {
		if tag, slack, body, ok := parseSlackEvent(externalID, message.Content[0].Text); ok {
			slack = slices.DeleteFunc(slack, func(a xml.Attr) bool { return a.Name.Local == "permalink" })
			c := message.Content[0]
			c.Text = body
			message.Content = []llm.Content{c}
			return wrapMessageForLLM(message, tag, append(attrs, slack...)...)
		}
	}
	return wrapMessageForLLM(message, "external_message", attrs...)
}

// typedUserForLLM mirrors ListTypedUserMessages: machine notices and tool
// results aren't reply targets, even when they have the user role. Compaction
// copies are still the user's messages.
func typedUserForLLM(message llm.Message, rawUserData []byte) bool {
	if message.Role != llm.MessageRoleUser {
		return false
	}
	for _, content := range message.Content {
		if content.Type == llm.ContentTypeToolResult {
			return false
		}
	}
	if len(rawUserData) == 0 || string(rawUserData) == "null" {
		return true
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(rawUserData, &data); err != nil {
		return false
	}
	for key := range data {
		if key != "compaction_carried" && key != carriedFromKey && key != "live_delivery_id" {
			return false
		}
	}
	return true
}

func liveDeliveryIDFromUserData(rawUserData []byte) string {
	var data liveDeliveryUserData
	if json.Unmarshal(rawUserData, &data) != nil {
		return ""
	}
	return data.DeliveryID
}

func wrapMessageForLLM(message llm.Message, tag string, attrs ...xml.Attr) (llm.Message, error) {
	opening, err := xmlProvenanceOpeningTag(tag, attrs...)
	if err != nil {
		return message, fmt.Errorf("encode %s tag: %w", tag, err)
	}
	closing := "</" + tag + ">"

	message.Content = append([]llm.Content(nil), message.Content...)
	firstText, lastText := -1, -1
	for i := range message.Content {
		if message.Content[i].Type != llm.ContentTypeText || message.Content[i].MediaType != "" {
			continue
		}
		if !isAppContext(message.Content[i]) {
			message.Content[i].Text = xmlProvenanceText(message.Content[i].Text)
		}
		if firstText < 0 {
			firstText = i
		}
		lastText = i
	}
	if firstText < 0 {
		if tag != "user_message" && tag != "external_message" {
			return message, fmt.Errorf("%s message has no text content", tag)
		}
		message.Content = append([]llm.Content{{Type: llm.ContentTypeText, Text: opening}}, message.Content...)
		message.Content = append(message.Content, llm.Content{Type: llm.ContentTypeText, Text: closing})
		return message, nil
	}
	message.Content[firstText].Text = opening + "\n" + message.Content[firstText].Text
	message.Content[lastText].Text += "\n" + closing
	return message, nil
}
