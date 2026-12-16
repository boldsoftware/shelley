-- What each conversation is waiting on, as last judged.
--
-- After a turn ends, the model is asked whether the conversation now waits
-- on its user (the agent is done, or needs them) or on work of its own, such
-- as a subagent. The answer is recorded in the message log, in the turn_end
-- of a marker row (type slug) appended after the turn:
--
--   {"sequence_id": N, "awaiting": "user"}
--
-- where N is the sequence_id of the message that ended the turn, and
-- awaiting is "user" or "work". It has a
-- column of its own because shipped apps show a row's user_data as its text
-- when the row has no llm_data.
ALTER TABLE messages ADD COLUMN turn_end TEXT;

-- A record holds for as long as its turn end is the conversation's latest
-- word: the conversation is not working, and the message at N is still the
-- latest of the conversation proper (user, agent, tool, error) and of the
-- current generation. Conversations with no such record have no row here.
--
-- The walk back from the conversation's end passes only what was appended
-- after the last turn, so this costs a few index seeks per conversation.
--
-- Migrations that rebuild messages or conversations must drop and recreate
-- this view.
CREATE VIEW conversation_awaiting AS
SELECT c.conversation_id, r.turn_end ->> '$.awaiting' AS awaiting
FROM (
    SELECT c.conversation_id, (
        SELECT CASE WHEN m.generation = c.current_generation THEN m.sequence_id END
        FROM messages m
        WHERE m.conversation_id = c.conversation_id
          AND m.type IN ('user', 'agent', 'tool', 'error')
        ORDER BY m.sequence_id DESC LIMIT 1) AS turn_end
    FROM conversations c
    WHERE NOT c.agent_working) c
JOIN messages r ON r.conversation_id = c.conversation_id
    AND r.sequence_id > c.turn_end
    AND r.turn_end ->> '$.sequence_id' = c.turn_end;
