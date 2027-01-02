-- name: CreateConversation :one
INSERT INTO conversations (conversation_id, slug, user_initiated, cwd, model, conversation_options)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING *;

-- name: CreateDraftConversation :one
-- Creates a conversation in draft state with the given initial draft text.
-- Drafts have no messages; the chat handler clears is_draft / draft when
-- the user sends their first message via PromoteDraftConversation.
INSERT INTO conversations (conversation_id, slug, user_initiated, cwd, model, conversation_options, is_draft, draft, draft_updated_at)
VALUES (sqlc.arg(conversation_id), sqlc.arg(slug), TRUE, sqlc.arg(cwd), sqlc.arg(model), sqlc.arg(conversation_options), TRUE, sqlc.arg(draft),
    strftime('%Y-%m-%d %H:%M:%f', CAST(sqlc.arg(now) AS TEXT)))
RETURNING *;

-- name: UpdateConversationDraft :one
-- Partially updates a conversation's composer fields: any NULL argument
-- keeps the current value (text, model, and cwd each update independently).
-- The text (draft) is the composer's unsent message, saved for any
-- conversation; changing it stamps draft_updated_at, the version clients
-- reconcile against: the time to the millisecond, or a millisecond past the
-- last stamp if that is no earlier, so each version has its own stamp.
-- model and cwd are a draft's alone: a started conversation's cwd is
-- immutable and its model only changes through the /model loop switch, so
-- naming either yields no rows (ErrConversationNotDraft), atomically with a
-- concurrent promotion. A draft's updated_at bumps so the conversation list
-- reorders; a started conversation's stays, so saving its text leaves the
-- list as it is. now is the transaction's time, to the millisecond.
UPDATE conversations
SET draft = COALESCE(sqlc.narg('draft'), draft),
    draft_updated_at = CASE
      WHEN sqlc.narg('draft') IS NULL OR sqlc.narg('draft') = draft THEN draft_updated_at
      ELSE MAX(strftime('%Y-%m-%d %H:%M:%f', CAST(sqlc.arg(now) AS TEXT)),
               COALESCE(strftime('%Y-%m-%d %H:%M:%f', draft_updated_at, '+0.001 seconds'), ''))
    END,
    model = COALESCE(sqlc.narg('model'), model),
    cwd = COALESCE(sqlc.narg('cwd'), cwd),
    updated_at = CASE WHEN is_draft THEN strftime('%Y-%m-%d %H:%M:%S', CAST(sqlc.arg(now) AS TEXT)) ELSE updated_at END
WHERE conversation_id = sqlc.arg('conversation_id')
  AND (is_draft = TRUE OR (sqlc.narg('model') IS NULL AND sqlc.narg('cwd') IS NULL))
RETURNING *;

-- name: PromoteDraftConversation :one
-- Clears the draft state when the user sends the first message. The text
-- stays: the write that records or queues the message clears what it
-- consumed (see SentDraft), so a send that fails after promoting keeps it.
UPDATE conversations
SET is_draft = FALSE, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ? AND is_draft = TRUE
RETURNING *;

-- name: ClearConversationDraft :exec
-- Clears the composer's saved text once a message sent from it went out.
UPDATE conversations
SET draft = '',
    draft_updated_at = MAX(strftime('%Y-%m-%d %H:%M:%f', CAST(sqlc.arg(now) AS TEXT)),
                           COALESCE(strftime('%Y-%m-%d %H:%M:%f', draft_updated_at, '+0.001 seconds'), ''))
WHERE conversation_id = sqlc.arg(conversation_id) AND draft <> '';

-- name: GetConversation :one
SELECT * FROM conversations
WHERE conversation_id = ?;

-- name: GetConversationAwaiting :one
-- See conversation_awaiting; '' where it has no row.
SELECT CAST(COALESCE((
  SELECT a.verdict FROM conversation_awaiting a
   WHERE a.conversation_id = sqlc.arg('conversation_id')), '') AS TEXT) AS verdict;

-- name: GetConversationBySlug :one
SELECT * FROM conversations
WHERE slug = ?;

-- name: ListConversations :many
SELECT sqlc.embed(c),
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(m.sequence_id) FROM messages m
     WHERE m.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- participants_json: the distinct exe.dev accounts that authored messages in
  -- this conversation (messages.user_email, stamped from the X-ExeDev-Email
  -- header), as a JSON array. The order is SQLite's business, so
  -- db.decodeParticipants sorts it: the conversation-list patch stream hashes
  -- the marshalled list, and an unstable order would emit spurious diffs.
  -- Rides idx_messages_participants (a partial covering index over authored
  -- messages), so this costs one index seek per listed conversation.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT m.user_email, COUNT(*) AS message_count
          FROM messages m
         WHERE m.conversation_id = c.conversation_id
           AND m.user_email IS NOT NULL AND m.user_email <> ''
         GROUP BY m.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  -- Subagents ride idx_conversations_parent_id; running jobs ride
  -- idx_background_jobs_running.
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
WHERE c.archived = FALSE AND c.parent_conversation_id IS NULL
ORDER BY c.updated_at DESC
LIMIT ? OFFSET ?;

-- name: ListConversationsByID :many
-- The list rows of the conversations @ids, as ListConversations has them.
SELECT sqlc.embed(c),
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(m.sequence_id) FROM messages m
     WHERE m.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- See participants_json note on ListConversations.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT m.user_email, COUNT(*) AS message_count
          FROM messages m
         WHERE m.conversation_id = c.conversation_id
           AND m.user_email IS NOT NULL AND m.user_email <> ''
         GROUP BY m.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
WHERE c.conversation_id IN (sqlc.slice('ids'));

-- name: ListAllConversations :many
-- Like ListConversations but includes subagents. Used by the conversation
-- list patch stream so the UI can render subagents inline and pick up their
-- working state from diffs alone.
SELECT sqlc.embed(c),
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(m.sequence_id) FROM messages m
     WHERE m.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- See participants_json note on ListConversations.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT m.user_email, COUNT(*) AS message_count
          FROM messages m
         WHERE m.conversation_id = c.conversation_id
           AND m.user_email IS NOT NULL AND m.user_email <> ''
         GROUP BY m.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  -- Subagents ride idx_conversations_parent_id; running jobs ride
  -- idx_background_jobs_running.
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
WHERE c.archived = FALSE
ORDER BY c.updated_at DESC
LIMIT ? OFFSET ?;

-- name: ListArchivedConversations :many
SELECT * FROM conversations
WHERE archived = TRUE
ORDER BY updated_at DESC
LIMIT ? OFFSET ?;

-- name: SearchConversations :many
SELECT sqlc.embed(c),
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(m.sequence_id) FROM messages m
     WHERE m.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- See participants_json note on ListConversations.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT m.user_email, COUNT(*) AS message_count
          FROM messages m
         WHERE m.conversation_id = c.conversation_id
           AND m.user_email IS NOT NULL AND m.user_email <> ''
         GROUP BY m.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  -- Subagents ride idx_conversations_parent_id; running jobs ride
  -- idx_background_jobs_running.
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
WHERE c.slug LIKE '%' || ? || '%' AND c.archived = FALSE AND c.parent_conversation_id IS NULL
ORDER BY c.updated_at DESC
LIMIT ? OFFSET ?;

-- name: SearchConversationsWithMessages :many
-- Search conversations by slug OR message content (user messages and agent responses, not system prompts)
-- Includes both top-level conversations and subagent conversations
SELECT DISTINCT sqlc.embed(c),
  CAST(CASE WHEN c.slug LIKE '%' || sqlc.arg('query') || '%' THEN 0 ELSE 1 END AS INTEGER) AS slug_rank,
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(pm.sequence_id) FROM messages pm
     WHERE pm.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- See participants_json note on ListConversations.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT pm.user_email, COUNT(*) AS message_count
          FROM messages pm
         WHERE pm.conversation_id = c.conversation_id
           AND pm.user_email IS NOT NULL AND pm.user_email <> ''
         GROUP BY pm.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  -- Subagents ride idx_conversations_parent_id; running jobs ride
  -- idx_background_jobs_running.
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
LEFT JOIN messages m ON c.conversation_id = m.conversation_id AND m.type IN ('user', 'agent')
WHERE c.archived = FALSE
  AND (
    c.slug LIKE '%' || sqlc.arg('query') || '%'
    OR json_extract(m.user_data, '$.text') LIKE '%' || sqlc.arg('query') || '%'
    OR m.llm_data LIKE '%' || sqlc.arg('query') || '%'
  )
ORDER BY slug_rank, c.updated_at DESC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: SearchConversationsFTSList :many
-- Top-level conversations matching either a slug substring or an FTS5 MATCH
-- against messages_fts, with slug matches first. The caller builds
-- both the LIKE pattern (with %, _, \ pre-escaped) and the MATCH
-- expression from user input.
WITH fts_hits AS (
  SELECT DISTINCT m.conversation_id
  FROM messages_fts
  CROSS JOIN messages m ON m.rowid = messages_fts.rowid
  CROSS JOIN conversations eligible ON eligible.conversation_id = m.conversation_id
  WHERE messages_fts MATCH @fts_match
    AND eligible.parent_conversation_id IS NULL
    AND eligible.archived = sqlc.arg('archived')
    AND json_extract(eligible.conversation_options, '$.kind') IS NOT 'search'
  ORDER BY eligible.updated_at DESC
  LIMIT sqlc.arg('limit') + sqlc.arg('offset')
)
SELECT sqlc.embed(c),
  CAST(CASE WHEN c.slug LIKE sqlc.arg('slug_like') ESCAPE '\' THEN 0 ELSE 1 END AS INTEGER) AS slug_rank,
  -- See conversation_previews.
  CAST(COALESCE((
    SELECT p.preview_packed FROM conversation_previews p
     WHERE p.conversation_id = c.conversation_id), '') AS TEXT) AS preview_packed,
  CAST(COALESCE((
    SELECT MAX(m.sequence_id) FROM messages m
     WHERE m.conversation_id = c.conversation_id), 0) AS INTEGER) AS max_sequence_id,
  -- See participants_json note on ListConversations.
  CAST(COALESCE((
    SELECT json_group_array(json_object(
             'email', participant.user_email,
             'message_count', participant.message_count))
      FROM (
        SELECT m.user_email, COUNT(*) AS message_count
          FROM messages m
         WHERE m.conversation_id = c.conversation_id
           AND m.user_email IS NOT NULL AND m.user_email <> ''
         GROUP BY m.user_email
      ) participant), '[]') AS TEXT) AS participants_json,
  -- Subagents ride idx_conversations_parent_id; running jobs ride
  -- idx_background_jobs_running.
  CAST((SELECT COUNT(*) FROM conversations sub
         WHERE sub.parent_conversation_id = c.conversation_id) AS INTEGER) AS subagent_count,
  CAST((SELECT COUNT(*) FROM background_jobs bj
         WHERE bj.conversation_id = c.conversation_id AND NOT bj.exited) AS INTEGER) AS running_background_jobs,
  -- See conversation_awaiting; '' where it has no row.
  CAST(COALESCE((
    SELECT a.verdict FROM conversation_awaiting a
     WHERE a.conversation_id = c.conversation_id), '') AS TEXT) AS verdict
FROM conversations c
WHERE c.parent_conversation_id IS NULL
  AND c.archived = sqlc.arg('archived')
  AND json_extract(c.conversation_options, '$.kind') IS NOT 'search'
  AND (
    c.slug LIKE @slug_like ESCAPE '\'
    OR c.conversation_id IN (SELECT conversation_id FROM fts_hits)
  )
ORDER BY slug_rank, c.archived ASC, c.updated_at DESC
LIMIT sqlc.arg('limit') OFFSET sqlc.arg('offset');

-- name: SearchArchivedConversations :many
SELECT * FROM conversations
WHERE slug LIKE '%' || ? || '%' AND archived = TRUE
ORDER BY updated_at DESC
LIMIT ? OFFSET ?;

-- name: UpdateConversationSlug :one
UPDATE conversations
SET slug = ?, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?
RETURNING *;

-- name: UpdateConversationTimestamp :exec
UPDATE conversations
SET updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?;

-- name: IncrementConversationGeneration :one
UPDATE conversations
SET current_generation = current_generation + 1,
    turn_interrupted = FALSE,
    updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?
RETURNING *;

-- name: SetConversationGeneration :one
-- Used to roll back a failed compaction: the generation counter is bumped
-- before summarization runs, so on failure we restore the previous value to
-- keep the old (intact) generation active.
UPDATE conversations
SET current_generation = sqlc.arg('current_generation'),
    turn_interrupted = sqlc.arg('turn_interrupted'),
    updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = sqlc.arg('conversation_id')
RETURNING *;

-- name: DeleteConversation :exec
DELETE FROM conversations
WHERE conversation_id = ?;

-- name: CountConversations :one
SELECT COUNT(*) FROM conversations WHERE archived = FALSE AND parent_conversation_id IS NULL;

-- name: ArchiveConversation :one
UPDATE conversations
SET archived = TRUE
WHERE conversation_id = ?
RETURNING *;

-- name: ArchiveFinishedConversation :one
-- Recheck the clicked turn, and never archive anything that would unpin
-- the Assistant or delete a VM (including one the conversation left).
UPDATE conversations SET archived = TRUE
WHERE conversations.conversation_id = sqlc.arg(conversation_id)
  AND NOT archived AND NOT is_draft AND parent_conversation_id IS NULL
  AND NOT agent_working AND NOT turn_interrupted AND draft = '' AND queued_messages = '[]'
  AND EXISTS (
    SELECT 1 FROM conversation_awaiting a WHERE a.conversation_id = conversations.conversation_id
      AND a.verdict ->> '$.sequence_id' = CAST(sqlc.arg(finished_seq) AS INTEGER)
      AND a.awaiting = 'user'
      AND a.verdict ->> '$.wait_details.archive_reason' IN ('user_closed', 'verified_delivery', 'standalone_answer'))
  AND NOT EXISTS (SELECT 1 FROM background_jobs j WHERE j.conversation_id = conversations.conversation_id
                  AND (NOT j.exited OR NOT j.notified))
  AND NOT EXISTS (SELECT 1 FROM action_runs r WHERE r.conversation_id = conversations.conversation_id
                  AND r.status = 'running')
  AND NOT EXISTS (SELECT 1 FROM pinned_assistant p WHERE p.conversation_id = conversations.conversation_id)
  AND NOT EXISTS (SELECT 1 FROM conversation_vms v WHERE v.conversation_id = conversations.conversation_id
                  AND NOT v.shared AND v.status NOT IN ('deleted', 'kept'))
RETURNING *;

-- name: UnarchiveConversation :one
UPDATE conversations
SET archived = FALSE, moved_to = NULL
WHERE conversation_id = ?
RETURNING *;

-- name: MarkConversationMoved :one
UPDATE conversations
SET archived = TRUE, moved_to = sqlc.arg(moved_to)
WHERE conversation_id = sqlc.arg(conversation_id)
RETURNING *;

-- name: UpdateConversationCwd :one
UPDATE conversations
SET cwd = ?, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?
RETURNING *;


-- name: CreateSubagentConversation :one
INSERT INTO conversations (conversation_id, slug, user_initiated, cwd, parent_conversation_id)
VALUES (?, ?, FALSE, ?, ?)
RETURNING *;

-- name: GetSubagents :many
SELECT * FROM conversations
WHERE parent_conversation_id = ?
ORDER BY created_at ASC;

-- name: GetSubagentUsage :many
-- Per-call LLM usage across all descendant conversations (subagents,
-- recursively). Powers the "plus $X for subagents" line in the token-cost
-- graph; the parent's own usage is not included. Returned one row per call
-- (not aggregated) so handleSubagentUsage can price each call by the
-- context-size tier its prompt lands in before summing.
WITH RECURSIVE descendants(conversation_id) AS (
  SELECT p.conversation_id FROM conversations p WHERE p.parent_conversation_id = ?
  UNION ALL
  SELECT c.conversation_id FROM conversations c
  JOIN descendants d ON c.parent_conversation_id = d.conversation_id
)
SELECT
  m.model_name,
  m.llm_api_url,
  CAST(COALESCE(m.usage_data ->> 'input_tokens', 0) AS INTEGER) AS input_tokens,
  CAST(COALESCE(m.usage_data ->> 'cache_creation_input_tokens', 0) AS INTEGER) AS cache_creation_input_tokens,
  CAST(COALESCE(m.usage_data ->> 'cache_read_input_tokens', 0) AS INTEGER) AS cache_read_input_tokens,
  CAST(COALESCE(m.usage_data ->> 'output_tokens', 0) AS INTEGER) AS output_tokens
-- CROSS JOIN keeps the small descendants set outermost. A regular JOIN lets
-- SQLite start from every agent message, which makes this query scan the full
-- messages table even when the conversation has no subagents.
FROM descendants d
CROSS JOIN messages m INDEXED BY idx_messages_conv_type_seq
WHERE m.conversation_id = d.conversation_id
  AND m.type = 'agent' AND m.usage_data IS NOT NULL
  -- Synthetic end-of-turn markers have usage_data but no tokens.
  AND (m.usage_data ->> 'input_tokens' > 0
    OR m.usage_data ->> 'cache_creation_input_tokens' > 0
    OR m.usage_data ->> 'cache_read_input_tokens' > 0
    OR m.usage_data ->> 'output_tokens' > 0);

-- name: GetSubagentOtherUsage :many
-- Per-entry indirect LLM usage (messages.other_usage_data entries) across all
-- descendant conversations (subagents, recursively). Folded into
-- handleSubagentUsage's totals alongside GetSubagentUsage; the parent's own
-- indirect usage rides on its own messages instead. Returned one row per
-- entry (not aggregated) so each can be priced by its context-size tier.
WITH RECURSIVE descendants(conversation_id) AS (
  SELECT p.conversation_id FROM conversations p WHERE p.parent_conversation_id = ?
  UNION ALL
  SELECT c.conversation_id FROM conversations c
  JOIN descendants d ON c.parent_conversation_id = d.conversation_id
)
SELECT
  CAST(COALESCE(je.value ->> 'model', '') AS TEXT) AS model_name,
  CAST(COALESCE(je.value ->> 'url', '') AS TEXT) AS llm_api_url,
  CAST(COALESCE(je.value ->> 'input_tokens', 0) AS INTEGER) AS input_tokens,
  CAST(COALESCE(je.value ->> 'cache_creation_input_tokens', 0) AS INTEGER) AS cache_creation_input_tokens,
  CAST(COALESCE(je.value ->> 'cache_read_input_tokens', 0) AS INTEGER) AS cache_read_input_tokens,
  CAST(COALESCE(je.value ->> 'output_tokens', 0) AS INTEGER) AS output_tokens
-- Keep descendants outermost here too, before expanding each matching
-- message's JSON. See GetSubagentUsage above.
FROM descendants d
CROSS JOIN messages m INDEXED BY idx_messages_conversation_id
CROSS JOIN json_each(m.other_usage_data) je
WHERE m.conversation_id = d.conversation_id
  AND m.other_usage_data IS NOT NULL;

-- name: GetConversationBySlugAndParent :one
SELECT * FROM conversations
WHERE slug = ? AND parent_conversation_id = ?;

-- name: UpdateConversationModel :exec
UPDATE conversations
SET model = ?
WHERE conversation_id = ? AND model IS NULL;

-- name: ForceUpdateConversationModel :exec
UPDATE conversations
SET model = ?, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?;

-- name: GetConversationOptions :one
SELECT conversation_options FROM conversations
WHERE conversation_id = ?;

-- name: UpdateConversationOptions :exec
UPDATE conversations
SET conversation_options = ?
WHERE conversation_id = ?;

-- name: GetConversationQueuedMessages :one
SELECT queued_messages FROM conversations
WHERE conversation_id = ?;

-- name: UpdateConversationQueuedMessages :exec
-- Replaces the queued-messages JSON array and bumps updated_at so the
-- conversation re-sorts and a list-patch diff is emitted for the change.
UPDATE conversations
SET queued_messages = ?, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?;

-- name: UpdateConversationParent :one
UPDATE conversations
SET parent_conversation_id = ?, updated_at = CURRENT_TIMESTAMP
WHERE conversation_id = ?
RETURNING *;

-- name: SetConversationAgentWorking :exec
-- Sets the agent_working flag. Starting any turn also resolves a prior
-- interruption: the user either clicked Continue or deliberately sent new
-- input instead. Deliberately does NOT bump updated_at; runtime state changes
-- must not reorder the conversation list.
UPDATE conversations
SET agent_working = sqlc.arg('agent_working'),
    turn_interrupted = CASE
      WHEN sqlc.arg('agent_working') THEN FALSE
      ELSE turn_interrupted
    END
WHERE conversation_id = sqlc.arg('conversation_id');

-- name: SetConversationTurnInterrupted :exec
-- Records durable user-facing restart state without adding transcript rows or
-- reordering the conversation list.
UPDATE conversations
SET turn_interrupted = sqlc.arg('turn_interrupted')
WHERE conversation_id = sqlc.arg('conversation_id');

-- name: ClaimInterruptedTurn :execrows
-- Atomically moves a manually resumed conversation from interrupted+idle to
-- working. The guard makes duplicate clicks and cross-request races harmless.
UPDATE conversations
SET turn_interrupted = FALSE,
    agent_working = TRUE
WHERE conversation_id = sqlc.arg('conversation_id')
  AND turn_interrupted = TRUE
  AND agent_working = FALSE
  AND parent_conversation_id IS NULL;

-- name: ClaimUpgradeInterruptedTurn :execrows
-- Atomically validates the durable turn version captured before listeners
-- opened and marks that exact stale turn claimed. The marker is hidden while
-- agent_working is true, survives another crash as a manual interruption, and
-- prevents duplicate resume workers. New user work changes the message version.
UPDATE conversations
SET turn_interrupted = TRUE
WHERE conversations.conversation_id = sqlc.arg('conversation_id')
  AND conversations.agent_working = TRUE
  AND conversations.turn_interrupted = FALSE
  AND conversations.current_generation = sqlc.arg('current_generation')
  AND (SELECT COALESCE(MAX(sequence_id), 0)
       FROM messages
       WHERE messages.conversation_id = conversations.conversation_id
         AND messages.type = 'user') = sqlc.arg('max_user_sequence_id');

-- name: FinishUpgradeInterruptedTurn :execrows
-- Clears the hidden claim immediately before the automatic retry. Failures
-- after this point restore the visible manual interruption state.
UPDATE conversations
SET turn_interrupted = FALSE
WHERE conversation_id = sqlc.arg('conversation_id')
  AND agent_working = TRUE
  AND turn_interrupted = TRUE;

-- name: MarkUpgradeResumeInterrupted :execrows
-- Converts a failed automatic resume into the ordinary manual-recovery state,
-- but only while the startup token still names the same durable turn.
-- Subagents have no manual resume; they just become idle.
UPDATE conversations
SET agent_working = FALSE,
    turn_interrupted = conversations.parent_conversation_id IS NULL
WHERE conversations.conversation_id = sqlc.arg('conversation_id')
  AND conversations.agent_working = TRUE
  AND conversations.current_generation = sqlc.arg('current_generation')
  AND (SELECT COALESCE(MAX(sequence_id), 0)
       FROM messages
       WHERE messages.conversation_id = conversations.conversation_id
         AND messages.type = 'user') = sqlc.arg('max_user_sequence_id');

-- name: ResetAllAgentWorking :exec
-- Called on server startup to clear any stale TRUE values left over from a
-- previous process that exited mid-turn. Does not bump updated_at.
UPDATE conversations
SET agent_working = FALSE
WHERE agent_working = TRUE;

-- name: ListAgentWorkingConversationIDs :many
-- Conversations left with agent_working = TRUE by the previous process. Used
-- on the resume-after-upgrade path (see DB.ConsumeResumeAfterUpgrade) to find
-- the turns that were interrupted by the upgrade restart.
SELECT conversation_id FROM conversations
WHERE agent_working = TRUE
ORDER BY updated_at DESC;

-- name: SearchConversationsFTSSnippets :many
-- Best-ranked snippet per conversation for the given conversation IDs.
-- snippet(table, columnIndex=-1 (any), start, end, ellipsis, tokenCount).
WITH ranked AS (
  SELECT m.conversation_id, m.message_id,
         CAST(m.rowid AS INTEGER) AS message_rowid,
         row_number() OVER (
           PARTITION BY m.conversation_id
           ORDER BY hits.rank
         ) AS rank_in_conversation
  FROM messages m
  JOIN messages_fts hits ON hits.rowid = m.rowid
  WHERE hits.messages_fts MATCH @fts_match
    AND m.conversation_id IN (sqlc.slice('conv_ids'))
)
SELECT ranked.conversation_id, ranked.message_id,
       snippet(messages_fts, 0, sqlc.arg(mark_start), sqlc.arg(mark_end), '...', 16) AS snippet
-- Keep FTS outermost so the prefix scan starts once, not once per snippet.
FROM messages_fts
CROSS JOIN ranked ON ranked.message_rowid = messages_fts.rowid
WHERE ranked.rank_in_conversation = 1
  AND messages_fts.messages_fts MATCH @fts_match;

-- name: UpdateConversationTags :one
-- Tagging is a metadata-only edit; deliberately does not bump updated_at
-- so retagging old conversations doesn't reorder the list.
UPDATE conversations
SET tags = ?
WHERE conversation_id = ?
RETURNING *;

-- name: ListConversationsWithQueuedTranscriptions :many
-- Every conversation (archived or not) whose durable queue holds a
-- transcription item. Used once at startup to recover detached workers.
SELECT * FROM conversations
WHERE queued_messages LIKE '%"kind":"transcription"%'
ORDER BY created_at ASC;

-- name: CreateChannelConversation :one
INSERT INTO conversations (conversation_id, user_initiated, model, conversation_options, external_conversation_id, external_endpoint)
VALUES (?, TRUE, ?, ?, ?, ?)
RETURNING *;

-- name: ListChannelConversationsWithQueuedMessages :many
-- Conversations with queued messages nobody may be watching: those bound to
-- an external chat, and those holding a project action's report or, unless
-- archived, a texted message, party line message or restart notice. Drained
-- at startup.
SELECT * FROM conversations
WHERE queued_messages != '[]' AND (external_conversation_id IS NOT NULL OR EXISTS (
    SELECT 1 FROM json_each(CASE WHEN json_valid(queued_messages) THEN queued_messages ELSE '[]' END)
    WHERE CASE WHEN type = 'object' THEN (
       json_extract(value, '$.user_data.action_run_id') IS NOT NULL
       OR (NOT conversations.archived AND json_extract(value, '$.external_message_id') IS NOT NULL)
       OR (NOT conversations.archived AND json_extract(value, '$.user_data.partyline_line') IS NOT NULL)
       OR (NOT conversations.archived AND NOT conversations.turn_interrupted
           AND json_extract(value, '$.user_data.interrupted_subagent_id') IS NOT NULL)
    ) ELSE FALSE END
))
ORDER BY created_at ASC;

-- name: ImportConversation :exec
-- Inserts a conversation copied from another Shelley, unarchived and idle.
INSERT INTO conversations (conversation_id, slug, user_initiated, created_at, updated_at, cwd, archived,
    parent_conversation_id, model, conversation_options, current_generation, agent_working, tags, turn_interrupted)
VALUES (sqlc.arg(conversation_id), sqlc.arg(slug), sqlc.arg(user_initiated),
    CAST(sqlc.arg(created_at) AS TEXT), CAST(sqlc.arg(updated_at) AS TEXT), sqlc.arg(cwd), FALSE,
    sqlc.arg(parent_conversation_id), sqlc.arg(model), sqlc.arg(conversation_options), sqlc.arg(current_generation),
    FALSE, sqlc.arg(tags), sqlc.arg(turn_interrupted));

-- name: CountConversationsByGeneration :many
-- Conversations with messages by their current generation.
SELECT c.current_generation, COUNT(*) AS count
FROM conversations c
WHERE EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.conversation_id)
GROUP BY c.current_generation
ORDER BY c.current_generation;

-- name: SetNextPromptSuggestion :exec
-- Leaves the conversation list order alone. A suggestion for an older turn
-- never replaces one for a newer turn.
UPDATE conversations
SET next_prompt_suggestion = sqlc.arg('next_prompt_suggestion'),
    next_prompt_quick_replies = sqlc.arg('next_prompt_quick_replies'),
    next_prompt_suggestion_seq = sqlc.arg('next_prompt_suggestion_seq')
WHERE conversation_id = sqlc.arg('conversation_id')
  AND next_prompt_suggestion_seq <= sqlc.arg('next_prompt_suggestion_seq');

-- name: CountWorkingSubagents :many
-- For each conversation with busy subagents, how many: subagents, at any
-- depth, that are working or have a running background job. Busy
-- conversations ride idx_conversations_working and
-- idx_background_jobs_running; each step up rides the primary key (the
-- CROSS JOINs keep SQLite walking up from them, not scanning subagents).
WITH RECURSIVE busy(id) AS (
  SELECT conversation_id AS id FROM conversations WHERE agent_working
  UNION
  SELECT conversation_id AS id FROM background_jobs WHERE NOT exited
), ancestors(busy_id, id) AS (
  SELECT busy.id AS busy_id, c.parent_conversation_id AS id
    FROM busy CROSS JOIN conversations c ON c.conversation_id = busy.id
   WHERE c.parent_conversation_id IS NOT NULL
  UNION
  SELECT a.busy_id, c.parent_conversation_id AS id
    FROM ancestors a CROSS JOIN conversations c ON c.conversation_id = a.id
   WHERE c.parent_conversation_id IS NOT NULL
)
SELECT CAST(id AS TEXT) AS conversation_id, CAST(COUNT(*) AS INTEGER) AS working
FROM ancestors GROUP BY id;

-- name: RankedSearchRowCount :one
-- The number of rows in messages_fts, for BM25's idf (see RankedSearch).
-- Counting the docsize shadow table is quick; counting messages_fts is not.
SELECT COUNT(*) FROM messages_fts_docsize;

-- name: RankedSearchTermCount :one
-- The number of messages one term (an FTS5 phrase) matches, for its idf.
SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH @fts_match;

-- name: RankedSearchHits :many
-- The messages that best match @fts_match by FTS5's BM25, at most
-- @hit_limit, with their conversation and who wrote them: the user (a user
-- message without user_data), a tool (a ToolResult, Type 6, or a
-- background job's notice), or an agent (all else, as other conversations'
-- messages and Shelley's notices). Only those rows are read from messages.
-- The first "Type": in llm_data is Content[0]'s (llm.Message and
-- llm.Content marshal Role, then ID, then Type), and finding it is much
-- cheaper than parsing a tool's long output as JSON.
WITH hits AS (
  SELECT messages_fts.rowid AS message_rowid, bm25(messages_fts) AS score
  FROM messages_fts
  WHERE messages_fts MATCH @fts_match
  ORDER BY rank
  LIMIT @hit_limit
)
SELECT CAST(hits.message_rowid AS INTEGER) AS message_rowid,
  m.conversation_id,
  CAST(hits.score AS REAL) AS score,
  CAST(CASE
    WHEN m.type = 'agent' THEN 'agent'
    WHEN m.user_data IS NULL
      AND substr(m.llm_data, instr(m.llm_data, '"Type":') + 7, 2) = '6,' THEN 'tool'
    WHEN m.user_data IS NULL THEN 'user'
    WHEN json_valid(m.user_data) AND (m.user_data ->> '$.background_job_id') IS NOT NULL THEN 'tool'
    ELSE 'agent'
  END AS TEXT) AS field
FROM hits
CROSS JOIN messages m ON m.rowid = hits.message_rowid;

-- name: RankedSearchSnippets :many
-- Snippets of the messages @fts_match matches among @message_rowids. The
-- "= 1" keeps FTS5 from looking each rowid up, which would expand a prefix
-- term once per message: it filters FTS5's matches instead.
SELECT CAST(rowid AS INTEGER) AS message_rowid,
  CAST(snippet(messages_fts, 0, sqlc.arg(mark_start), sqlc.arg(mark_end), '...', 16) AS TEXT) AS snippet
FROM messages_fts
WHERE messages_fts MATCH @fts_match
  AND (rowid IN (sqlc.slice('message_rowids'))) = 1;

-- name: RankedSearchConversations :many
-- Every conversation, as RankedSearch needs it: subagents to find their
-- top-level conversation, top-level ones to match slugs and to answer.
SELECT conversation_id, parent_conversation_id, slug, updated_at, archived, agent_working,
  CAST(CASE WHEN json_valid(conversation_options)
       THEN conversation_options ->> '$.kind' IS 'search' ELSE 0 END AS INTEGER) AS search_kind
FROM conversations;
