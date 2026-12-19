-- name: RecordConversationName :exec
INSERT INTO conversation_names (conversation_id, slug, source, reason, sequence_id)
VALUES (sqlc.arg(conversation_id), sqlc.arg(slug), sqlc.arg(source), sqlc.arg(reason),
  (SELECT COALESCE(MAX(sequence_id), 0) FROM messages WHERE conversation_id = sqlc.arg(conversation_id)));

-- name: ListConversationNames :many
SELECT * FROM conversation_names WHERE conversation_id = ? ORDER BY id;

-- name: GetConversationByFormerSlug :one
-- The conversation that most recently had slug, for redirecting old links.
SELECT c.* FROM conversation_names n
JOIN conversations c ON c.conversation_id = n.conversation_id
WHERE n.slug = ?
ORDER BY n.id DESC
LIMIT 1;

-- name: SlugHeldElsewhere :one
-- Whether a conversation other than conversation_id has or once had slug.
SELECT EXISTS (
  SELECT 1 FROM conversations c WHERE c.slug = sqlc.arg(slug) AND c.conversation_id != sqlc.arg(conversation_id)
  UNION ALL
  SELECT 1 FROM conversation_names n WHERE n.slug = sqlc.arg(slug) AND n.conversation_id != sqlc.arg(conversation_id)
);

-- name: RecordLegacyConversationName :exec
-- Records the conversation's slug as legacy if it has one but no history:
-- the name it had before history began.
INSERT INTO conversation_names (conversation_id, slug, source, sequence_id)
SELECT c.conversation_id, c.slug, 'legacy', 0 FROM conversations c
WHERE c.conversation_id = ? AND c.slug IS NOT NULL AND c.slug != ''
  AND NOT EXISTS (SELECT 1 FROM conversation_names n WHERE n.conversation_id = c.conversation_id);
