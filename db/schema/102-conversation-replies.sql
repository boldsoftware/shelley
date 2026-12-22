-- One pending reply address per conversation: where its next announced turn
-- end is posted, once, in place of the pushes that tell the user. See "Reply
-- addresses" in API.md.
CREATE TABLE conversation_replies (
    conversation_id TEXT PRIMARY KEY REFERENCES conversations(conversation_id) ON DELETE CASCADE,
    reply_id TEXT NOT NULL
);
