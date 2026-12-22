package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"
)

// replyIDPattern is what a reply address's ID looks like: it becomes a path
// segment of a URL.
var replyIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

// checkReplyID rejects a chat request's reply_id that is not a reply
// address's ID. None is fine.
func checkReplyID(replyID string) error {
	if replyID != "" && !replyIDPattern.MatchString(replyID) {
		return errors.New("reply_id is not a reply address's ID")
	}
	return nil
}

// sendReply posts to reply address replyID that the conversation awaits
// whoever sent the prompt the address came with. The exe.dev notify
// integration tells them, from its own records; the post says only which
// conversation.
func (s *Server) sendReply(ctx context.Context, conversationID, replyID string) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, exeNotifyGatewayURL+"reply/"+replyID, nil)
	if err != nil {
		s.logger.Warn("failed to create reply request", "conversationID", conversationID, "error", err)
		return
	}
	req.Header.Set(shelleyConversationIDHeader, conversationID)
	resp, err := s.hookHTTPClient().Do(req)
	if err != nil {
		s.logger.Warn("failed to send reply", "conversationID", conversationID, "error", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 400 {
		s.logger.Warn("reply refused", "conversationID", conversationID, "status", resp.Status)
	}
}
