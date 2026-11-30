-- The conversation list counts each conversation's working subagents by
-- walking up from the working ones (see CountWorkingSubagents); few
-- conversations work at once.
CREATE INDEX idx_conversations_working ON conversations(conversation_id) WHERE agent_working;
