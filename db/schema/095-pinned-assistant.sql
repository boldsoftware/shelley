-- The Assistant is pinned again, not the newest conversation with the
-- Assistant profile (088): an agent, a client, or a scheduled job that
-- creates a conversation with the profile no longer replaces the
-- Assistant. The conversation the rule picks now stays the Assistant.
CREATE TABLE pinned_assistant (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    conversation_id TEXT NOT NULL REFERENCES conversations(conversation_id) ON DELETE CASCADE
);
INSERT INTO pinned_assistant (singleton, conversation_id) SELECT 1, assistant_id FROM workspace_assistant;

DROP INDEX idx_conversations_assistant;
DROP VIEW workspace_assistant;

-- workspace_conversations reads this view by name, so it needs no change.
-- An archived Assistant, which only archiving it as it is pinned makes, is
-- none.
CREATE VIEW workspace_assistant AS
SELECT p.conversation_id AS assistant_id FROM pinned_assistant p
JOIN conversations c ON c.conversation_id = p.conversation_id
WHERE NOT c.archived;
