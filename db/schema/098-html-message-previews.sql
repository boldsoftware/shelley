-- 084's conversation_previews, except that a message_user call with format
-- html doesn't count: its text is a page, not words to show in a list. The
-- reply before it previews instead.
--
-- Migrations that rebuild messages or conversations must drop and recreate
-- this view.
DROP VIEW conversation_previews;
CREATE VIEW conversation_previews AS
SELECT c.conversation_id, (
    SELECT strftime('%Y-%m-%dT%H:%M:%SZ', m.created_at) || substr((
        SELECT CASE je.value ->> 'Type'
                WHEN 2 THEN CASE WHEN NOT c.chat THEN je.value ->> 'Text' END
                WHEN 5 THEN CASE WHEN je.value ->> 'ToolName' IN ('message_user', 'send_to_thread', 'send_to_channel')
                        AND je.value ->> '$.ToolInput.format' IS NOT 'html'
                    THEN trim(je.value ->> '$.ToolInput.text', char(9, 10, 11, 12, 13, 32)) END
            END AS reply
        FROM jsonb_each(m.llm_data, '$.Content') je
        WHERE reply <> ''
        ORDER BY je.key DESC LIMIT 1), 1, 300)
    FROM messages m
    WHERE m.conversation_id = c.conversation_id AND m.type = 'agent'
      AND EXISTS (
        SELECT CASE je.value ->> 'Type'
                WHEN 2 THEN CASE WHEN NOT c.chat THEN je.value ->> 'Text' END
                WHEN 5 THEN CASE WHEN je.value ->> 'ToolName' IN ('message_user', 'send_to_thread', 'send_to_channel')
                        AND je.value ->> '$.ToolInput.format' IS NOT 'html'
                    THEN trim(je.value ->> '$.ToolInput.text', char(9, 10, 11, 12, 13, 32)) END
            END AS reply
        FROM jsonb_each(m.llm_data, '$.Content') je
        WHERE reply <> '')
    ORDER BY m.sequence_id DESC LIMIT 1) AS preview_packed
FROM (
    SELECT conversation_id, CASE WHEN json_valid(conversation_options)
            THEN conversation_options ->> '$.tool_overrides.message_user' END IS 'on' AS chat
    FROM conversations) c;
