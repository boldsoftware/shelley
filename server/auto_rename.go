package server

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"shelley.exe.dev/db"
	"shelley.exe.dev/featureflags"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/slug"
)

// FlagAutoRename lets the request after a conversation's first turn rename
// it, now that the reply shows what the work is.
var FlagAutoRename = featureflags.Register(featureflags.Flag{
	Name:        "auto-rename",
	Description: "After its first reply, Shelley may rename a conversation. Names you set are never changed.",
	Default:     false,
})

//go:embed auto_rename_prompt.txt
var autoRenamePrompt string

const (
	autoRenamePurpose        = "auto_rename"
	autoRenameReasonMaxRunes = 200
)

// renameOffer is a turn-end request's chance to name the conversation.
type renameOffer struct {
	// current is the name from the first message, or "" before it arrives.
	current string
}

// autoRenameOffer returns the conversation's chance to be renamed after the
// turn that ended at endSeq, or nil if it has none: only the first turn may
// rename it, and only from the name its first message got, or none.
func (s *Server) autoRenameOffer(ctx context.Context, conversationID string, endSeq int64) (*renameOffer, error) {
	if on, err := s.flagOn(ctx, FlagAutoRename); err != nil || !on {
		return nil, err
	}
	conversation, err := s.db.GetConversationByID(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	names, err := s.db.ListConversationNames(ctx, conversationID)
	if err != nil || !db.FirstTurnMayRename(conversation, names) {
		return nil, err
	}
	if later, err := s.db.HasTurnEndBefore(ctx, conversationID, endSeq); err != nil || later {
		return nil, err
	}
	users, err := s.db.ListTypedUserMessages(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	turns := map[int64]bool{}
	for _, u := range users {
		seq, err := originSequenceID(u)
		if err != nil {
			return nil, err
		}
		turns[seq] = true
	}
	if len(turns) != 1 {
		return nil, nil
	}
	return &renameOffer{current: derefString(conversation.Slug)}, nil
}

// prompt is the turn-end prompt's rename section.
func (o *renameOffer) prompt() string {
	return fmt.Sprintf(autoRenamePrompt, slug.NamingGuide, o.current)
}

// parseRename returns the new name and reason resp gives, or "" for none. A
// reply that breaks the requested format is an error.
func (o *renameOffer) parseRename(resp *llm.Response) (string, string, error) {
	var reply struct {
		Rename *struct {
			Name   string `json:"name"`
			Reason string `json:"reason"`
		} `json:"rename"`
	}
	if err := json.Unmarshal([]byte(unfence(llm.FirstText(resp))), &reply); err != nil {
		return "", "", fmt.Errorf("decode %q: %w", llm.FirstText(resp), err)
	}
	if reply.Rename == nil {
		return "", "", nil
	}
	name := slug.Sanitize(reply.Rename.Name)
	reason := strings.TrimSpace(reply.Rename.Reason)
	if name == "" {
		return "", "", fmt.Errorf("unusable name %q", reply.Rename.Name)
	}
	if name == o.current {
		return "", "", nil
	}
	if reason == "" || !oneLine(reason, autoRenameReasonMaxRunes) {
		return "", "", fmt.Errorf("reason not one line of 1 to %d characters: %q", autoRenameReasonMaxRunes, reason)
	}
	return name, reason, nil
}

// autoRename names the conversation as resp says, if it does, the
// conversation's name may still change after its first turn, and no user
// message has come since that turn ended at endSeq. The first turn's name
// wins over the first message's, even one that arrived meanwhile.
func (cm *ConversationManager) autoRename(ctx context.Context, offer *renameOffer, endSeq int64, resp *llm.Response) error {
	name, reason, err := offer.parseRename(resp)
	if err != nil || name == "" {
		return err
	}
	renamed, notice, err := cm.server.db.AutoRenameConversation(ctx, cm.conversationID, endSeq, name, reason)
	if err != nil || renamed == "" {
		return err
	}
	cm.logger.Info("Renamed conversation after its first turn", "to", renamed, "reason", reason)
	if notice == nil {
		cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID)
	} else {
		cm.server.notifySubscribers(context.WithoutCancel(ctx), cm.conversationID, *notice)
	}
	return nil
}
