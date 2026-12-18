-- name: UpsertPartylineSubscription :exec
INSERT INTO partyline_subscriptions (conversation_id, line_id, url, name, cursor)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (conversation_id, line_id) DO UPDATE SET url = excluded.url, name = excluded.name, cursor = MAX(cursor, excluded.cursor);

-- name: ListConversationPartylineSubscriptions :many
SELECT * FROM partyline_subscriptions WHERE conversation_id = ? ORDER BY line_id;

-- name: ListPartylineSubscriptionsByURL :many
SELECT * FROM partyline_subscriptions WHERE url = ? ORDER BY conversation_id;

-- name: ListPartylineURLs :many
SELECT DISTINCT url FROM partyline_subscriptions;

-- name: SetPartylineCursor :exec
UPDATE partyline_subscriptions SET cursor = ? WHERE conversation_id = ? AND line_id = ?;

-- name: DeletePartylineSubscription :exec
DELETE FROM partyline_subscriptions WHERE conversation_id = ? AND line_id = ?;
