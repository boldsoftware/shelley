-- Every name a conversation has been given since this table appeared, oldest
-- first. Old links by slug redirect through it, and auto-renaming reads it to
-- learn who chose the current name and how long it has stood.
CREATE TABLE conversation_names (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(conversation_id) ON DELETE CASCADE,
    slug TEXT NOT NULL,
    -- Who chose it: generated (from the first message), auto (renamed after a
    -- turn), user, or another program (hook, project, fork, ...).
    source TEXT NOT NULL,
    reason TEXT NOT NULL DEFAULT '',
    -- The conversation's latest message when the name was given.
    sequence_id INTEGER NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_conversation_names_conversation ON conversation_names(conversation_id, id);
CREATE INDEX idx_conversation_names_slug ON conversation_names(slug, id);
