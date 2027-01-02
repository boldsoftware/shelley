-- Expose the whole current judgment, including input and wait details.
DROP VIEW conversation_awaiting;
CREATE VIEW conversation_awaiting AS
SELECT conversation_id, verdict ->> '$.awaiting' AS awaiting, verdict
FROM (
    SELECT c.conversation_id, (
        SELECT r.turn_end
        FROM messages r
        WHERE r.conversation_id = c.conversation_id
          AND r.sequence_id > c.turn_end
          AND r.turn_end ->> '$.sequence_id' = c.turn_end
        ORDER BY r.sequence_id DESC LIMIT 1) AS verdict
    FROM (
        SELECT c.conversation_id, (
            SELECT CASE WHEN m.generation = c.current_generation THEN m.sequence_id END
            FROM messages m
            WHERE m.conversation_id = c.conversation_id
              AND m.type IN ('user', 'agent', 'tool', 'error')
            ORDER BY m.sequence_id DESC LIMIT 1) AS turn_end
        FROM conversations c
        WHERE NOT c.agent_working) c)
WHERE verdict IS NOT NULL;
