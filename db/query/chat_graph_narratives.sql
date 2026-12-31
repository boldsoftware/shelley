-- name: GetChatGraphNarrative :one
SELECT payload FROM chat_graph_narratives WHERE conversation_id = ?;

-- name: PutChatGraphNarrative :exec
INSERT INTO chat_graph_narratives (conversation_id, payload)
VALUES (?, ?)
ON CONFLICT (conversation_id) DO UPDATE SET payload = excluded.payload;
