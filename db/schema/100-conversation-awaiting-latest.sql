-- A turn end's record can be superseded.
--
-- What a conversation awaits can change with no turn to say so: work it
-- waited on (a subagent, a background job) ends without starting one, and
-- now it waits on its user. Records never change, so the server appends
-- another for the same turn end, and the latest record of a turn end is the
-- one that holds.
--
-- Otherwise as before (see 099-conversation-awaiting.sql): a turn end's
-- record holds while the conversation is not working and the message that
-- ended the turn is still the latest of the conversation proper and of the
-- current generation. Conversations with no such record have no row here.
DROP VIEW conversation_awaiting;
CREATE VIEW conversation_awaiting AS
SELECT conversation_id, awaiting
FROM (
    SELECT c.conversation_id, (
        SELECT r.turn_end ->> '$.awaiting'
        FROM messages r
        WHERE r.conversation_id = c.conversation_id
          AND r.sequence_id > c.turn_end
          AND r.turn_end ->> '$.sequence_id' = c.turn_end
        ORDER BY r.sequence_id DESC LIMIT 1) AS awaiting
    FROM (
        SELECT c.conversation_id, (
            SELECT CASE WHEN m.generation = c.current_generation THEN m.sequence_id END
            FROM messages m
            WHERE m.conversation_id = c.conversation_id
              AND m.type IN ('user', 'agent', 'tool', 'error')
            ORDER BY m.sequence_id DESC LIMIT 1) AS turn_end
        FROM conversations c
        WHERE NOT c.agent_working) c)
WHERE awaiting IS NOT NULL;
