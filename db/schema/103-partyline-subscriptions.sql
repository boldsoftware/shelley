-- The party lines conversations subscribe to (see server/partyline.go):
-- Shelley reads each line and delivers its new messages into the
-- conversations subscribed to it.
CREATE TABLE partyline_subscriptions (
    conversation_id TEXT NOT NULL REFERENCES conversations(conversation_id) ON DELETE CASCADE,
    line_id TEXT NOT NULL,
    -- The line's API URL. An external link's holds its secret.
    url TEXT NOT NULL,
    -- Who the conversation posts as.
    name TEXT NOT NULL,
    -- The newest message the conversation has been given.
    cursor INTEGER NOT NULL,
    PRIMARY KEY (conversation_id, line_id)
);

CREATE INDEX partyline_subscriptions_url ON partyline_subscriptions(url);

-- An archived conversation leaves its party lines.
CREATE TRIGGER partyline_subscriptions_archive AFTER UPDATE OF archived ON conversations
WHEN NEW.archived
BEGIN
    DELETE FROM partyline_subscriptions WHERE conversation_id = NEW.conversation_id;
END;
