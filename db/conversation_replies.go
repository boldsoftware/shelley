package db

import (
	"context"
	"database/sql"
	"errors"

	"shelley.exe.dev/db/generated"
)

// ConversationReply returns the conversation's reply address; "" if it has
// none.
func (db *DB) ConversationReply(ctx context.Context, conversationID string) (string, error) {
	replyID, err := db.QueriesRes(ctx, func(q *generated.Queries) (string, error) {
		return q.GetConversationReply(ctx, conversationID)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return replyID, err
}

// SpendConversationReply forgets the conversation's reply address, if it is
// still replyID.
func (db *DB) SpendConversationReply(ctx context.Context, conversationID, replyID string) error {
	return db.QueriesTx(ctx, func(q *generated.Queries) error {
		return q.DeleteConversationReply(ctx, generated.DeleteConversationReplyParams{ConversationID: conversationID, ReplyID: replyID})
	})
}
