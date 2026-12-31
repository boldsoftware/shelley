CREATE TABLE chat_graph_narratives (
    conversation_id TEXT PRIMARY KEY REFERENCES conversations(conversation_id) ON DELETE CASCADE,
    payload TEXT NOT NULL
);
