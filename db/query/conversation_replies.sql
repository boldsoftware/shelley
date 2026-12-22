-- name: SetConversationReply :exec
INSERT INTO conversation_replies (conversation_id, reply_id) VALUES (?, ?)
ON CONFLICT (conversation_id) DO UPDATE SET reply_id = excluded.reply_id;

-- name: GetConversationReply :one
SELECT reply_id FROM conversation_replies WHERE conversation_id = ?;

-- name: DeleteConversationReply :exec
DELETE FROM conversation_replies WHERE conversation_id = ? AND reply_id = ?;
