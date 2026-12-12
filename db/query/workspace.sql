-- name: WorkspaceMode :one
SELECT CAST(EXISTS (SELECT 1 FROM feature_flags WHERE name = 'workspace' AND trim(value) = 'true') AS BOOLEAN);

-- name: GetAssistantID :one
SELECT assistant_id FROM workspace_assistant;

-- name: PinAssistant :exec
-- Makes the conversation the Assistant, in place of any other.
INSERT INTO pinned_assistant (singleton, conversation_id) VALUES (1, ?)
ON CONFLICT (singleton) DO UPDATE SET conversation_id = excluded.conversation_id;

-- name: UnpinAssistant :exec
-- Lets the conversation go as the Assistant, should it be.
DELETE FROM pinned_assistant WHERE conversation_id = ?;

-- name: GetWorkspaceConversation :one
SELECT * FROM workspace_conversations WHERE conversation_id = ?;

-- name: ListWorkspaceConversations :many
SELECT * FROM workspace_conversations ORDER BY conversation_id;

-- name: HasDependentWork :one
-- Whether a subagent of the conversation (at any depth) is working,
-- interrupted, or has queued messages, or a background job in the family
-- is running or unreported.
WITH RECURSIVE family(id) AS (
    SELECT CAST(sqlc.arg(conversation_id) AS TEXT)
    UNION SELECT c.conversation_id FROM conversations c JOIN family f ON c.parent_conversation_id = f.id
)
SELECT CAST(EXISTS (
    SELECT 1 FROM conversations c JOIN family f ON c.conversation_id = f.id
    WHERE c.conversation_id != sqlc.arg(conversation_id)
      AND (c.agent_working OR c.turn_interrupted OR c.queued_messages NOT IN ('[]', '', 'null'))
    UNION ALL
    SELECT 1 FROM background_jobs b JOIN family f ON b.conversation_id = f.id WHERE NOT b.exited OR NOT b.notified
) AS BOOLEAN);

-- name: SetConversationProfile :exec
UPDATE conversations
SET conversation_options = json_set(
    CASE WHEN json_valid(conversation_options) THEN conversation_options ELSE '{}' END,
    '$.profile', CAST(sqlc.arg(profile) AS TEXT))
WHERE conversation_id = sqlc.arg(conversation_id);

-- name: LabelAssistant :exec
-- Gives the conversation the Assistant profile, turns on the tools it
-- answers with (tools, a JSON object) unless it chose otherwise, and turns
-- notifications off. Settings it didn't take from that profile stay its
-- own (settings_edited).
UPDATE conversations
SET conversation_options = json_set(
    CASE WHEN NOT json_valid(conversation_options) THEN '{}'
        WHEN json_type(conversation_options) = 'object' THEN conversation_options ELSE '{}' END,
    '$.profile', 'Assistant', '$.settings_edited', json('true'), '$.disable_notifications', json('true'),
    '$.tool_overrides', json_patch(
        CAST(sqlc.arg(tools) AS TEXT),
        CASE WHEN NOT json_valid(conversation_options) THEN '{}'
            WHEN json_type(conversation_options, '$.tool_overrides') = 'object' THEN json_extract(conversation_options, '$.tool_overrides')
            ELSE '{}' END))
WHERE conversation_id = sqlc.arg(conversation_id)
  AND CASE WHEN json_valid(conversation_options) THEN json_extract(conversation_options, '$.profile') END IS NOT 'Assistant';

-- name: RenameConversationsProfile :exec
UPDATE conversations
SET conversation_options = json_set(conversation_options, '$.profile', CAST(sqlc.arg(to_profile) AS TEXT))
WHERE CASE WHEN json_valid(conversation_options) THEN json_extract(conversation_options, '$.profile') END = sqlc.arg(from_profile);

-- name: HasRunningAction :one
SELECT CAST(EXISTS (SELECT 1 FROM action_runs WHERE conversation_id = ? AND status = 'running') AS BOOLEAN);

-- name: HasAnyRunningAction :one
SELECT CAST(EXISTS (SELECT 1 FROM action_runs WHERE status = 'running') AS BOOLEAN);

-- name: CreateActionRun :exec
INSERT INTO action_runs (id, conversation_id, profile, action_id, label, command, status, started_at, archive_on_success, report)
VALUES (?, ?, ?, ?, ?, ?, 'running', ?, ?, ?);

-- name: GetActionRun :one
SELECT * FROM action_runs WHERE id = ?;

-- name: ListDueActionReports :many
SELECT * FROM action_runs WHERE status != 'running' AND report = 'pending' ORDER BY started_at, id;

-- name: ListWorkspaceActionRuns :many
-- Running runs, recent ones, and each conversation's latest, which its
-- transcript shows until it reports. GET /api/action-runs/{id} has the rest.
SELECT id, conversation_id, profile, action_id, label, status, started_at, finished_at, exit_code, report
FROM action_runs
WHERE status = 'running' OR id IN (
    SELECT id FROM action_runs WHERE status != 'running' ORDER BY started_at DESC, id DESC LIMIT 20
) OR id = (
    SELECT latest.id FROM action_runs latest
    WHERE latest.conversation_id = action_runs.conversation_id
    ORDER BY latest.started_at DESC, latest.id DESC LIMIT 1
)
ORDER BY started_at, id;

-- name: SetActionRunOutput :exec
UPDATE action_runs SET output = ? WHERE id = ?;

-- name: FinishActionRun :exec
UPDATE action_runs SET status = ?, error = ?, finished_at = ?, exit_code = ? WHERE id = ?;

-- name: MarkActionRunArchived :exec
UPDATE action_runs SET archived = TRUE WHERE id = ?;

-- name: InterruptRunningActionRuns :exec
UPDATE action_runs
SET status = 'interrupted', error = 'Server restarted; command outcome is unknown. The conversation was not archived.', finished_at = ?
WHERE status = 'running';

-- name: InterruptActionRun :execrows
UPDATE action_runs SET status = 'interrupted', error = ?, finished_at = ?
WHERE id = ? AND status = 'running';

-- name: SetPendingActionReport :execrows
UPDATE action_runs SET report = ? WHERE id = ? AND report = 'pending';

-- name: RenameActionRunsProfile :exec
UPDATE action_runs SET profile = sqlc.arg(to_profile) WHERE profile = sqlc.arg(from_profile);

-- name: PromotableTextedConversation :one
-- The most recent texted chat's conversation that can become the Assistant:
-- one with an endpoint (not an old web chat's), top-level, unarchived, and
-- in no project.
SELECT c.conversation_id FROM conversations c
WHERE c.external_endpoint IS NOT NULL AND c.parent_conversation_id IS NULL AND NOT c.archived
  AND COALESCE(CASE WHEN json_valid(c.conversation_options) THEN json_extract(c.conversation_options, '$.profile') END, '')
      NOT IN (SELECT profile FROM profile_projects)
ORDER BY c.updated_at DESC LIMIT 1;

-- name: RouteTextedMessages :exec
-- Records the routes of a conversation's texted messages to its chat.
INSERT OR IGNORE INTO channel_message_routes (conversation_id, external_message_id, chat_id, endpoint)
SELECT m.conversation_id, m.external_message_id, c.external_conversation_id, c.external_endpoint
FROM messages m JOIN conversations c ON c.conversation_id = m.conversation_id
WHERE m.conversation_id = ? AND m.external_message_id IS NOT NULL
  AND c.external_conversation_id IS NOT NULL AND c.external_endpoint IS NOT NULL;

-- name: UnbindChatConversation :exec
-- Unbinds a conversation from its chat.
UPDATE conversations SET external_conversation_id = NULL, external_endpoint = NULL
WHERE conversation_id = ?;
