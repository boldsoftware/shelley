# Shelley HTTP/SSE API

This document describes the API contract between a Shelley server and its
clients (the web UI, the iOS app, the CLI in `client/`, and tests). All
routes are mounted under `/api/` unless noted; the version endpoint is at
`/version`.

## Capabilities

```
GET /version
```

Returns build info plus `capabilities` (string list). Capabilities
advertise optional, additive features that clients can opt into when
present; a client that doesn't recognize a capability just doesn't use
it, and an older server that doesn't ship the field is equivalent to
advertising none.

Capabilities advertise optional behavior. Current capabilities include
`thinking-levels`, `drafts`, `queued-transcriptions`, `composer-text`,
`mark-unread`, `conversation-tail`, `turn-seen`, `assistant-pin`,
`conversation-transfer`, and `download`; clients that do
not recognize one ignore it.

## Stream architecture

The server derives the conversation list from the database and publishes
RFC-6902 JSON Patch diffs on a single unified SSE stream:

- `GET /api/stream2` — unified SSE: per-conversation messages **and**
  conversation-list patches.
- `GET /api/conversations/snapshot` — seed the patch stream with the
  current list and its content hash.
- Previews are embedded in each conversation list row (`preview`,
  `preview_updated_at`).
- `GET /api/conversation/<id>/stream` survives for non-web clients (iOS,
  CLI, tests) but new clients should use `/api/stream2`.

The patch stream is driven exclusively by `Pool.OnCommit`: every
successful write transaction triggers a recompute, and a `recomputeMu`
serializes recomputes so concurrent commits can't publish events out of
order. Each event carries `old_hash`/`new_hash`, letting clients
reconcile their state on every patch.

## Endpoints

### Versioning

- `GET /version` — `{tag, commit, commit_time, capabilities: [...]}`.
- `GET /version-check` — `{has_update, current_tag, latest_tag, ...}`.
- `GET /version-changelog` — markdown changelog.

### Conversation list

Unless noted, results exclude **archived** conversations.

- `GET /api/conversations?limit=&offset=` — top-level (non-subagent)
  unarchived conversations as plain rows. Used by iOS and the CLI.
- `GET /api/conversations/snapshot` — the current unarchived list
  including subagents, plus per-row state (working, git info, subagent
  count, preview) and the patch-stream hash. Used by the web UI on load.
  Response:
  ```json
  {
    "conversations": [ConversationWithState, ...],
    "hash": "<sha256 hex>"
  }
  ```
- `GET /api/conversations/archived` — archived list.
- `GET /api/conversations/search/ranked?q=&limit=` — read-only
  full-text search of all top-level conversations, archived or not, best
  match first. A slug with every term ranks above any conversation that
  only mentions them; then user messages weigh most, then agent text, then
  tool output. Every term must match in one message or
  the slug, except that a term in over a fifth of all messages is dropped
  while a rarer one remains; terms of four or more characters match
  prefixes. Only one search runs at a time. `limit` defaults
  to 20, at most 100. Each result is the conversation's list row, with
  `working` true if it or a subagent is working, its `score`, and its
  `matches`. Snippets mark matches with `\x02`...`\x03`; `field` is
  `slug`, `user`, `agent` or `tool`.
  ```json
  {"conversations": [{"conversation_id": "c...", "slug": "guest-kernel",
    "updated_at": "...", "archived": false, ..., "working": false,
    "score": 5.7,
    "matches": [{"field": "slug", "snippet": "guest-kernel"},
                {"field": "user", "snippet": "..."}]}]}
  ```
- `POST /api/conversations/new` — create a conversation and post the
  first user message. The request accepts `message`, optional `model` and
  `cwd`, and optional `conversation_options`:
  ```json
  {
    "message": "run the tests",
    "model": "glm-5.3-fireworks",
    "conversation_options": {
      "thinking_level": "high",
      "tool_overrides": {"bash": "off"},
      "disable_all_tools": false,
      "disable_notifications": true
    }
  }
  ```
  `thinking_level` is one of `off`, `minimal`, `low`, `medium`, `high`,
  `xhigh`, or `max`; the server also validates it against the selected model's
  advertised levels. Tool override values are `on` or `off`. With
  `disable_all_tools`, an explicit `on` override re-enables that tool.
  The conversation starts from the settings of the profile named by
  `conversation_options.profile`, or the default profile (see Profiles
  below). A non-empty `model` overrides the profile's, as do the
  `thinking_level`, `tool_overrides`, `tools_default_off`, `compact_nudge_tokens`,
  `disable_notifications`, and `system_prompt` options where present, even
  as `""`, `{}`, `0`, or `false`. `"assistant": true` makes the new
  conversation the Assistant (see Assistant below).
- `POST /api/conversations/distill-new-generation` — ask the agent of
  `source_conversation_id` to compact its context in place, enabling the
  `compact_in_place` tool if needed. Optional `instructions` are appended to
  the request. The request is queued behind a running turn.

`ConversationWithState` row shape:

| field | meaning |
|---|---|
| `conversation_id`, `slug`, `created_at`, `updated_at`, `cwd`, `archived`, `parent_conversation_id`, `model`, `conversation_options`, `current_generation`, `agent_working`, `user_initiated` | DB columns |
| `working` | mirror of `agent_working`, kept for the patch-stream contract |
| `is_draft` | the conversation has no messages yet (see `PUT /api/conversation/<id>/draft`) |
| `draft`, `draft_updated_at` | the composer's unsent text, in any conversation, and when it last changed (RFC 3339 to the millisecond, trailing zeros trimmed, so compare as times; each change stamps a later time; `null` until first saved). Non-empty text doesn't make a conversation a draft; only `is_draft` does |
| `git_repo_root`, `git_worktree_root`, `git_commit`, `git_subject` | optional, from a cached HEAD lookup keyed by `cwd` |
| `subagent_count` | number of subagent conversations whose `parent_conversation_id` matches this row |
| `running_background_jobs` | number of this conversation's background jobs still running |
| `subagents_working` | number of subagents, at any depth, that are working or have a running background job, counted in the same read as the row's `working`. Lets clients listing only top-level rows show a conversation busy while its own turn has ended; the patch stream updates it as subagents start and stop. Absent from older servers |
| `awaiting` | What the conversation waits on, by the model's verdict on its latest turn end: `"user"` (the agent is done, or needs them) or `"work"` of its own (a subagent, a job, a wakeup it scheduled). `"work"` becomes `"user"` once the subagents and jobs it waited on have all ended without starting another turn. `""` means there is no verdict: the conversation is working, the verdict hasn't come yet (usually a second or so after the turn ends), or there won't be one (the turn ended in an error, the model wasn't asked or gave no answer). Without a verdict, don't wait for one: judge by `working`, `subagents_working` and `running_background_jobs`, and the patch stream replaces the value if a verdict comes. Treat a value you don't know, or a missing field (older servers), as `""` |
| `preview`, `preview_updated_at` | the start (300 chars) of the agent's latest reply to the user, and that message's time (RFC 3339): the last text block, or the trimmed `text` of a `message_user` (except an `html` one), `send_to_thread` or `send_to_channel` call, in the newest agent message with one; with `message_user` on, text blocks don't count. Empty until there is one |
| `last_attention_at` | Server timestamp for the latest qualifying reply, error or directed notice, in Unix milliseconds. Absent until one arrives. |

#### Unread

`GET /api/conversations` adds the user's effective `read_at`, `unread_at`
(their unread mark, below; absent without one, or once a receipt reaches it)
and `unread`. A chat is unread
when `max(last_attention_at, unread_at) > max(first_seen_at, receipt.read_at)`.
The server starts tracking new messages at rollout. Existing users start at
rollout and new users start at their first visit. Successful `message_user`
deliveries advance the timestamp, including tool-only turns. Ordinary tool activity and user sends leave it unchanged.

Opening a chat in a focused, visible tab sends the observed reply timestamp to
`POST /api/conversation/<id>/read` as `{"read_at": number}`. The server returns
`{conversation_id, read_at}` and streams it to the same user's other devices.
A late acknowledgment cannot clear a newer reply or move a receipt backward.

`POST /api/conversation/<id>/unread` (capability `mark-unread`; no body) marks
the chat unread for the user, like Mail's "Mark as Unread", replies or not. It
returns `{conversation_id, unread_at}` and streams it to the user's other
devices as a private `conversation_unread` frame. `unread_at` is a server time
later than every receipt, and a repeated mark never moves it back. A receipt
clears the mark once its `read_at` reaches `unread_at`, so the acknowledgment
to send is `max(last_attention_at, unread_at)`; `read_at` may be any time up to
the later of the latest reply and the mark. A receipt for an earlier reply
leaves the mark. Clients that predate marks neither show them nor clear them,
except by reading a reply newer than the mark.

A mark should survive the view it was made in. A client showing the chat when
it learns of a new mark (it set the mark from that chat's menu, or another
device did) holds it: it sends no receipts for the chat, newer replies
included, until the user opens the chat again. Focus and visibility changes
are not openings; showing another chat (or none) and coming back, or loading
the page, is. Sending a message in the chat also reads it, and a receipt from
another device that reaches the mark ends the hold. A reconnect's
`conversation_reads` snapshot can bring a new mark for the shown chat; hold
that too. It follows the reconnect's list replay, so send no receipts on a new
connection before its snapshot. The first snapshot's marks are not new
(loading the page opened the chat), except one the client is still waiting
to hear back about. Send no receipts for a chat while marking it.

The global stream opens with a private `conversation_reads` snapshot containing
`{first_seen_at, receipts: [{conversation_id, read_at}], unread_marks: [{conversation_id, unread_at}]}`,
where `unread_marks` lists only marks no receipt has reached.
These timestamps are private to the requesting identity.

#### Turn seen

A top-level turn end is announced once the conversation waits on its user.
If the model's verdict (the row's `awaiting`) is `"user"`, that is when the
verdict comes, unless a queued message is about to start another turn. If it
is `"work"`, the turn end is announced only once the subagents and background
jobs the conversation waited on have all ended without starting another turn;
`awaiting` is then `"user"`. With no
verdict within 10 seconds, it is announced once no subagent or background
job is running.

An announced turn end streams its `notification_event` (`agent_done`) and runs
the hooks directory's `end-of-turn` script at once, but holds its pushes (the
exe.dev push, the conversation's end-of-turn hooks, and the notification
channels) for 5 seconds. `POST /api/conversation/<id>/seen` (capability
`turn-seen`) with `{"sequence_id": number}`, the highest sequence_id the client
rendered, returns 204. Within the 5 seconds, it cancels the pushes if
`sequence_id` reaches the conversation's latest at the turn end; after a push
went out, it clears that push from the user's devices once `sequence_id`
reaches the turn's. Sending a message does both, whatever the sequence_id,
and so does a turn the conversation starts by itself.

Send it only for the conversation on screen, while the user attends it: the
page is visible and focused, and they interacted with it by hand (pointer
presses and moves, keys, wheel, touch, focusing the window; not scrolls or
element focus, which the page makes itself) in the last 2 minutes. Send it when
the user starts to attend it, when it opens, once its messages render, and on
an `agent_done` for it, once it renders through the event's `sequence_id`
(the conversation's latest at the turn end; the event can stream ahead of the
turn's last messages).

#### Reply addresses

A message sent with `reply_id` (on `POST /api/conversations/new` or
`POST /api/conversation/<id>/chat`) asks that its sender be told, in the
user's place, when the conversation next waits on its user. `reply_id` is an
ID exe.dev gave the sender: at most 64 ASCII letters and digits, or the
request is a `400`. It becomes the conversation's reply address when the message is
recorded, replacing any the conversation had; a message without one leaves
the address alone.

The next announced turn end spends the address: Shelley posts once to
`https://notify.int.exe.xyz/reply/<reply_id>`, with the conversation's ID in
`Shelley-Conversation-Id` and no body, in place of that turn end's pushes
and at once, whether or not a client saw it or the post fails. The
`notification_event` and the `end-of-turn` script are as ever. Later turn
ends are pushed as usual.

### Single conversation

- `GET /api/conversation/<id>` — full API message history (compressed) plus
  conversation metadata. Message rows include `message_id`,
  `conversation_id`, `sequence_id`, `type`, `llm_data`, `user_data`,
  `usage_data`, `other_usage_data`, `created_at`, `display_data`, `generation`,
  `end_of_turn`, `llm_api_url`, `model_name`, `forked_from_message_id`, and
  `user_email`. The JSON-valued database columns (`llm_data`, `user_data`,
  `usage_data`, `other_usage_data`, and `display_data`) are encoded as JSON
  strings on the wire. `llm_data.Content` carries text, thinking, tool-use,
  and tool-result blocks. Provider continuation secrets and inline image data
  are removed before serving. A `slug` row may have `turn_end`,
  `{"sequence_id": N, "awaiting": "user"}`: the model's verdict on what the
  conversation waited on (`"user"` or `"work"`) when the turn ended with
  message N. It is recorded after that message and never changes. A later
  row for the same N supersedes it: the server adds one, with `"user"`, when
  the work the conversation waited on ends without starting another turn. The
  list row's `awaiting` is the latest turn end's, while it holds. `max_sequence_id`
  is the highest returned `sequence_id`; `context_window_size` is the newest
  context usage among the returned messages. Query params
  (`last_sequence_id` excludes the other two, else `400`):
    - `?last_sequence_id=<n>` — only messages with `sequence_id > n`.
    - `?tail=<n>` (capability `conversation-tail`; `1 <= n <= 2000`) — the
      newest `n` messages, in sequence order, for opening a long
      conversation; prefer it to the stream's `tail` frame, which proxies
      may hold back. Like the stream's `tail`, `n` counts visible messages;
      invisible bookkeeping rows (`slug`, `livetranscript`) from the window
      down to the next older visible message are returned too, so paging
      skips no stored row (forks may still have gaps in `sequence_id`).
      `context_window_size` is the conversation's, even when its usage
      precedes the page. `has_older: true` (omitted when false) says older
      visible messages exist.
    - `?before_sequence_id=<s>&tail=<n>` — the `n` messages just before
      `s` (pass the first `sequence_id` you hold), with `has_older`, to
      scroll up. These pages omit `max_sequence_id` and
      `context_window_size`, which describe the conversation's newest end.
- `GET /api/conversation/<id>/stream` — **legacy** SSE: messages, state,
  no list patches. Used by iOS, CLI, and Go tests; new clients should
  use `/api/stream2`. Query params:
    - `?last_sequence_id=<n>` — resume from `sequence_id > n`.
    - `?tail=<n>` — first frame contains only the last `n` messages.
  A `{"snapshot_complete": true}` frame follows the initial replay
  and precedes live updates.
- `POST /api/conversation/<id>/chat` — send a user message. A message of
  `/transcription <absolute uploaded-media path>` creates a durable specialized
  queued message and returns `202 {"status":"queued"}`. The path must name a
  regular file inside `/tmp/shelley-uploads`. A hidden low-reasoning child
  performs the transcription independently of the HTTP request. While it is
  working or failed, the item reserves its FIFO position; when ready, the
  ordinary queue drainer creates the immutable parent user turn. Optional
  context follows the path on subsequent lines of the command and is prepended
  to the transcript, preserving text and ready attachments that were present
  before recording. Video results include the original recording's path in
  that turn.
  Optional `draft_updated_at` is the row's `draft_updated_at` the sender's
  composer was synced to: the saved text the message was composed from. The
  send clears that text, in the same write that records or queues the
  message, unless it changed since (another client typed). `""` says the
  message consumed no saved text. Omitted, a started conversation's text is
  kept, since the sender need not be its composer (a push reply, the CLI);
  the message that promotes a draft clears the text the draft had then.
- `PUT /api/conversation/<id>/draft` — save composer state (capabilities
  `drafts` and `composer-text`): `{"draft"?, "model"?, "cwd"?}`; fields left
  out keep their values. Any conversation takes `draft`, the unsent text;
  `""` clears it. Changing it stamps `draft_updated_at`. Only a draft takes
  `model` and `cwd`; naming either for a started conversation is a `404`
  that saves nothing. Saving a started conversation's text leaves its
  `updated_at`, so the list keeps its order; a draft's moves. Responds with
  the conversation row. Clients debounce these writes, keep a local copy,
  and prefer it while it differs from the row's and is no older than the
  row's `draft_updated_at`.
- `POST /api/conversation/<id>/send-queued?queued_id=<id>` — interrupt the
  running turn and immediately drain the FIFO head. The supplied id must still
  name that head item.
- `POST /api/conversation/<id>/cancel-queued?queued_id=<id>` — cancel and remove
  one queued item. Omitting `queued_id` cancels the entire queue. Cancelling a
  working transcription also stops its hidden child.
- `POST /api/conversation/<id>/retry-queued?queued_id=<id>` — retry a failed
  queued transcription in place.
- `POST /api/conversation/<id>/cancel` — interrupt the running loop. This is
  the only way to stop a bash command still in the foreground; once it moves
  to the background, stop it alone with the kill endpoint below. A queued
  message moves a running command to the background within seconds.
- `GET /api/conversation/<id>/background-jobs` — the conversation's running
  background jobs (bash commands that outlived their tool call), oldest first:
  `[{job_id, command, tail, started_at}]`.
- `POST /api/conversation/<id>/background-jobs/<job_id>/kill` — stop a
  running job: `SIGTERM` to its process group, then `204`. `404` if it isn't
  running; `500` if it can't be signalled, which leaves it running. A job
  found already gone is reported now, also with `204`. Each job's exit
  reaches the conversation as a user message whose `user_data` has
  `background_job_id`, `command`, `exit_code` (absent if the job left no exit
  status), `duration`, `log_path` and `tail`. A job stopped through this
  endpoint also has `stopped_by_user: true`, and its text tells the agent the
  user stopped it and not to restart it unless asked.
- `POST /api/conversation/<id>/archive` / `unarchive`. Unarchiving clears
  `moved_to` (see Transfer below).
- `POST /api/conversation/<id>/hooks` — register an end-of-turn webhook.
- `POST /api/conversation/<id>/tags` — replace the conversation's tag list.
- `GET /api/conversation/<id>/settings` — the settings later turns use, and
  the profile they came from (a label; either may have changed since):
  ```json
  {"profile": "Research", "model": "claude-opus-5.5", "thinking_level": "high",
   "tool_overrides": {"browser": "off"}, "compact_nudge_tokens": 200000,
   "system_prompt": ""}
  ```
- `POST /api/conversation/<id>/settings` — change them. The body has the same
  fields; those left out keep their values, and `profile`, if present, first
  replaces all of them with that profile's. `"model": ""` means the server's
  default. When `thinking_level` is left out, a model that lacks the level
  rounds it to one it has; an explicit level the model lacks is a `400`, as
  are unknown fields. Responds with the settings now in effect. Unless only
  the profile label or `disable_notifications` changes, a running turn is
  stopped first, and queued
  messages then go out on the new settings (those the turn had already taken
  in end with it, as with Stop); `409` if another turn starts before the
  change lands.
  Changes record a `modelchange` message saying what changed (`profile_to`,
  `from`/`to`, `reasoning_to`, `tools_on`/`tools_off`, `compact_nudge_tokens`,
  `system_prompt_changed`, `text`, and the settings before, `previous`), just
  after a new `system` message if the template or the tools changed. A fork
  from before the change gets the settings before it. `409` if the
  conversation is archived or a draft (a draft's settings travel with its
  first message), for a custom `system_prompt` in a subagent, or for anything
  but the model and reasoning in a btw reader.
- `POST /api/conversation/<id>/live-session` — start a GPT-Live voice call:
  `{"sdp", "model"?, "cwd"?, "conversation_options"?}` (the settings only for
  a draft) → `201 {"session":{"id"},"transport":{"type","sdp"}}`. Shelley
  writes the voice prompt and holds the key. The session id also names
  Shelley's side of the call (capability `live-call-events`), which decides
  what the user's speech becomes, delivers it as `Spoken request:` chat
  messages (promoting a draft with the call's settings), and tells Live
  about typed messages and final replies. The client relays and follows:
  - `POST /api/conversation/<id>/live-session/<session>/events` —
    `{"events":[<Live data-channel event>...]}`, verbatim and in order, one
    request at a time. Shelley reads `session.input_transcript.delta`,
    `session.output_transcript.delta`, `session.delegation.created` and
    `session.closed`. `204`; `400` `Invalid live events`; `404` `Live call
    not found`.
  - `GET /api/conversation/<id>/live-session/<session>/stream` — SSE of
    instructions, `id` numbered; resume with `?after=<id>` or
    `Last-Event-ID`. `{"type":"send","event"}`: send `event` to Live;
    `{"type":"error","message"}`: show the error, `null` clears it;
    `{"type":"activity","handing_off"}`; `{"type":"stop","message"}`: end the
    call showing `message`. Unknown types are ignored. The call ends a
    minute after its last stream detaches.
  - `DELETE /api/conversation/<id>/live-session/<session>` — hang up: pending
    speech is dropped. `204`.
- `POST /api/conversation/<id>/live-message` — for clients without
  `live-call-events`: deliver one delegation the client decided on,
  `{"transcript", "voice_context"?, "model"?, "cwd"?,
  "conversation_options"?}` → chat's receipt.
- `GET /api/conversation/<id>/subagents` — direct child conversations. Clients
  can recurse through this endpoint when they need the complete descendant
  tree (for example, aggregate usage reporting).
- `POST /api/conversation/<id>/subagent` — start a subagent of top-level
  conversation `<id>` as its subagent tool would, without a turn in it, for
  programs (a timer, a watcher, CI) that hand finished work to an ongoing
  conversation: `{"prompt", "slug", "source", "model"?, "profile"?, "cwd"?}`
  → `202 {"conversation_id", "slug"}`. `source` names the program, as in
  chat; the subagent sees the prompt, with secrets taken out as in chat, as
  its parent's, sent via `source` (`<parent_message ... via="...">`,
  user_data `sender_via`). A slug the parent has continues that subagent,
  which keeps its model, profile and directory; a new one starts one, whose
  returned slug may differ. A new subagent's model, reasoning, tools and
  directory are the parent's, as for the tool (including edits to the
  parent's profile that it takes at its next turn), unless `model` (an ID),
  `profile` or `cwd` (absolute, on the parent's machine) say otherwise. The
  parent sees nothing until the subagent sends `message_parent`, which wakes
  it if idle. If the subagent fails to start (`500`, or `409` for a
  conflict), or its turn ends in an error before its final report, Shelley's
  notice, with the task, reaches the parent instead. A refused request
  starts nothing and tells the parent nothing: `400` for a bad one, unknown
  fields and a continued subagent's other model or changed tools included;
  `404`; `409` if the parent is archived, a draft, itself a subagent, or has
  no available model to take the report.
- `GET /api/conversation-by-slug/<slug>` — lookup by slug.

### Transfer

Capability `conversation-transfer`. A client moves a top-level conversation,
with its subagents, to another Shelley in three steps; files, the working
directory's contents, and background jobs stay where they are.

1. `GET /api/conversation/<id>/export` on the source returns the bundle:
   `{"conversation": <conversation row>, "messages": [<message row>...],
   "subagents": [<bundle>...]}`, rows as stored (the JSON-valued message
   columns as JSON strings), messages in `sequence_id` order. `409` if it
   can't move: it or a subagent is working, interrupted, or has queued
   messages or a background job not yet exited and reported; it is a
   subagent, a draft, the Assistant, bound to a chat, on a VM, or has a
   running action. `400` if it has messages forked from another
   conversation's. `404` if there is no such conversation.
2. `POST /api/conversations/import-bundle` on the target, with the bundle as
   the body, adds the conversation and its subagents with their ids,
   history, title (a taken slug gets a suffix), tags, model, and options
   (profile label included; end-of-turn hooks are dropped), unarchived,
   idle, and not unread. Each keeps its
   directory if that exists here, else takes the home directory. `201
   {"conversation_id", "slug", "cwd", "cwd_kept"}`: the top-level
   conversation's slug and directory here, and whether that is the source's.
   `409` if a conversation with its id is here (e.g. it moved here before
   and back); `400` for a malformed bundle. A refused import adds nothing.
3. `POST /api/conversation/<id>/moved` on the source, `{"to": "<http(s) URL of
   the conversation on the target>"}`, archives it and sets its `moved_to`
   to that URL, then returns the row. `409` if it can no longer move (it
   started working since the export); the target's copy then stays, and the
   source is unchanged.

`moved_to` is a conversation row column: `null`, or the URL. Clients showing
a conversation get it in `GET /api/conversation/<id>` and in its
`conversation` frames on `/api/stream2` and the legacy stream, and should
follow it. Unarchiving clears it.

### Unified stream

```
GET /api/stream2?conversation=<id>&conversation_list_hash=<h>&last_sequence_id=<n>
```

SSE stream. A single connection delivers per-conversation events
(messages, tool progress, stream deltas, conversation/state updates) for
**all** active conversations on the server, plus the conversation-list
patch stream. Every per-conversation event carries a top-level
`conversation_id` field for client-side routing.

All query params are optional:

- `conversation` — if set, the first frames replay that conversation's
  message history before live updates begin. It governs **backfill
  only**: live events for every conversation flow regardless.
- `conversation_list_hash` — the `hash` from the most recent snapshot
  or patch event the client successfully applied. The server uses it to
  decide whether to replay history or send a fresh reset event.
- `last_sequence_id`, `tail` — refine the `conversation` backfill, with
  the same semantics as on `/api/conversation/<id>/stream`. A
  `snapshot_complete` frame separates the initial replay (and an empty
  replay on connections without `conversation`) from live updates.

Event payload (`data: <json>`):

```ts
interface StreamResponse {
  // Routing key for per-conversation events. Always set on messages,
  // conversation, conversation_state, context_window_size, tool_progress,
  // and stream_delta. Empty for connection-scoped frames
  // (conversation_list_patch, heartbeat, snapshot_complete) and for
  // global events that already carry their own conversation reference
  // (notification_event).
  conversation_id?: string;

  // Per-conversation event payload. With a single stream serving every
  // active conversation, clients dispatch based on conversation_id.
  messages?: APIMessage[];
  conversation?: Conversation;
  conversation_state?: { conversation_id, working, model };
  context_window_size?: number;
  tool_progress?: ToolProgress;
  stream_delta?: StreamDelta;
  notification_event?: NotificationEvent;
  conversation_reads?: {
    first_seen_at: number;
    receipts: { conversation_id: string; read_at: number }[];
    unread_marks: { conversation_id: string; unread_at: number }[];
  };
  conversation_read?: { conversation_id: string; read_at: number };
  conversation_unread?: { conversation_id: string; unread_at: number };

  // Conversation-list patch stream:
  conversation_list_patch?: {
    old_hash: string | null,        // null on a reset event
    new_hash: string,
    patch: RFC6902Op[],             // ops with paths like "/0", "/0/working", etc.
    at: string,                     // RFC 3339
    reset?: true,                   // true for the seed event
  };

  heartbeat?: true;                 // sent every 30s if nothing else to say
  snapshot_complete?: true;         // once, after the initial replay
}
```

`stream_delta` carries part of the model reply being generated:

```ts
interface StreamDelta {
  type: "text" | "thinking";
  text: string;        // append to what this reply has streamed so far
  index: number;       // provider content-block index (not reliable for
                       // matching blocks in the saved message)
  seq: number;         // increases with each delta
  message_id?: string; // the message_id the reply will be saved under
}
```

`message_id` is the id the reply will have once it is saved. It is chosen
before the reply streams and stays the same if the request is retried, so
a client can treat the streaming reply and the saved message as one thing:

1. Append each delta's `text` to what its `message_id` has streamed.
2. When a message with that `message_id` arrives in `messages`, it replaces
   the streamed content. The saved message is authoritative, and its text
   can differ from what streamed. Ignore later deltas for that id.
3. A cancelled or failed request may save no message under its id. When an
   `end_of_turn` message arrives, discard streamed content whose message
   has not arrived. Do the same on reconnect, because deltas are not
   replayed.

Older servers do not send `message_id`. With them, clear the streamed
content when the next agent message arrives.

The `conversation_list_patch` operates on a document that is exactly the
`conversations` array returned by `/api/conversations/snapshot`. Clients
should:

1. `GET /api/conversations/snapshot` once to obtain `(state, hash)`.
2. Open `/api/stream2?conversation_list_hash=<hash>`.
3. For each `conversation_list_patch` event:
   - If `event.old_hash == null` or `event.reset`, replace local state
     with `event.patch[0].value`.
   - Otherwise, require `event.old_hash == currentHash`; apply
     `event.patch` via RFC 6902; assert `hashList(state) == new_hash`.
   - On any mismatch, drop local state and resume with the snapshot.

Reconnect semantics: the server keeps the last 100 patch events in
memory. If the client's `conversation_list_hash` matches one of those
boundaries, the server replays the missed patches; otherwise it sends a
fresh reset event.

After subscribing to live updates, every `/api/stream2` connection receives a
private `conversation_reads` timestamp snapshot. Later read receipts and unread
marks are sent as private `conversation_read` and `conversation_unread` frames
only to that identity. Merge snapshots, POST responses, and live frames per
conversation with `MAX(read_at)` and `MAX(unread_at)`; none changes a shared
conversation-list hash. The list rows carry no `unread`: compute it as above.

### Git

- `GET /api/git/repos` — repo discovery.
- `GET /api/git/diffs?cwd=` — staged/unstaged file lists.
- `GET /api/git/diffs/<commit>?cwd=` — committed file lists.
- `GET /api/git/file-diff/<path>?cwd=&base=&head=` — unified diff.
- `GET /api/git/graph?cwd=` — commit graph.
- `GET /api/git/commit-detail?cwd=&sha=` — single commit.
- `GET /api/git/commit-messages?cwd=` — recent commit messages.
- `POST /api/git/amend-message` — amend HEAD message.
- `POST /api/git/create-worktree` — `git worktree add`.

### Files & directories

- `GET /api/find-files?dir=&q=&content=skip&include_dirs=true` — fuzzy name
  search. `dir` is absolute; `q` is optional. `include_dirs` is an optional
  boolean (default false); enabling it includes nested and empty folders in
  name results. Invalid or repeated `include_dirs` values return 400.
  Results contain `search_dir` and `matches`; paths are relative to
  `search_dir`. Folder matches have `is_dir: true` and a trailing `/` in
  `path`; file matches omit `is_dir`. `content=only` always returns file-content
  hits, never folders. An explicit existing directory path without a trailing
  slash offers that folder itself when `include_dirs` is true; a trailing
  slash browses inside it. File-only callers retain their existing behavior.
- `GET /api/list-directory?path=` — directory listing.
- `POST /api/create-directory` — `mkdir -p`.
- `POST /api/write-file` — write a file.
- `POST /api/upload` — binary upload (multipart).
- `POST /api/upload/raw?filename=` — binary upload with the file content as
  the request body (no multipart framing). Newer clients prefer this to
  avoid building a multipart body on device. Older servers return 404/405;
  clients should fall back to the multipart endpoint.
- `GET /api/upload/raw` — empty `200 OK` if the server supports the raw
  upload endpoint; clients use this as a capability probe (older servers
  return 404/405).

- `GET /api/read?path=` — read a file (images served as `image/*`).
- `GET /api/download?path=&conversation_id=` (capability `download`) —
  the regular file at absolute `path` as an attachment
  (`Content-Disposition: attachment; filename=…`,
  `application/octet-stream`, `nosniff`), streamed, of any size. With the
  `conversation_id` of a VM conversation the file is on its VM, as for
  `read-file`. 400 for a relative path, 404 for no such regular file, 502
  when the VM can't be reached. `GET /api/message/<id>/download?path=`
  serves only the paths that message links.
- `POST /api/validate-cwd` — check whether a path is a valid working
  directory.
- `GET /api/user-agents-md` / `POST` — read/write the per-user
  AGENTS.md.

### Models, tools, notifications

- `GET /api/models` — available models.
- `GET /api/tools` — registered tool definitions.
- `GET/POST/PUT/DELETE /api/custom-models[/<id>]` — custom model CRUD.
  OpenAI-compatible models accept `reasoning_replay` as `auto`,
  `reasoning_content`, `thinking_chunks`, or `none`; responses include
  `resolved_reasoning_replay` when catalog resolution is known.
- `POST /api/custom-models-test` — test a custom model config.
- `GET/POST/PUT/DELETE /api/notification-channels[/<id>]`,
  `GET /api/notification-channel-types` — notification CRUD.

### Defaults

A key-value store of JSON values that clients keep their settings in
(capability `defaults`); Shelley itself never reads them. Prefix keys with
the client's name (exehome uses `exehome.`). A key is 1–128 letters,
digits, `.`, `_` or `-`, starting with a letter or digit; a value is any
JSON but `null`, at most 1 MiB compacted. An entry is `{"key", "value",
"version", "created_at", "updated_at"}`: `version` counts the key's
changes, deleting included, so it never repeats, even for a key made
again; the times are to the millisecond, and `updated_at` moves on every
change.

- `GET /api/defaults?prefix=` — `{"defaults": [entry, ...]}` whose keys
  start with `prefix` (literally; all if empty), by key.
- `GET /api/defaults/<key>` — the entry, or `404`.
- `POST /api/defaults/<key>` — `{"value", "version"?}` → the entry. Writing
  the value the key has makes no new version. With `version`, the write
  happens only if the key is at that version (`0`: it doesn't exist), else
  `409`, for read-modify-write.
- `DELETE /api/defaults/<key>?version=` — `204`, or `404`; with
  `version`, `409` unless the key is at it (`0`: it doesn't exist).

### Profiles

A profile is a named set of conversation settings: `model` (`""` means the
server's default model), `thinking_level` (`""` means the model's default),
`tool_overrides`, `compact_nudge_tokens` (`0` means the default),
`disable_notifications` (turn ends aren't announced: no push, email,
browser notification, or hooks), and `system_prompt`, a Go [text/template](https://pkg.go.dev/text/template)
(`""` means Shelley's built-in prompt, which changes with Shelley). Exactly
one profile is the default; new conversations start from it unless they name
another. A conversation records the profile it came from in
`conversation_options.profile`. Its settings are copy-on-write: until a
change of its own sets `conversation_options.settings_edited`, the
conversation takes the profile's edits at its next turn, with a marker saying
what changed. Switching to a profile clears the flag. A deleted profile
leaves the settings as they are.

`tools_default_off` sets the default for tools without an override: `true` means
off, `false` means Shelley's per-tool default. New and existing profiles
without the field use Shelley defaults.
Auto compaction uses its own On/Off setting, independent of this policy.
Changing the policy affects every other tool left on Default, including future
tools. Explicit `on` and `off` choices stay unchanged. In a
`disable_all_tools` (`-no-tools`) chat, only an explicit `on` enables a tool.

Shelley pre-installs `Default` (the coding profile, initially selected) and
`Assistant` (an opt-in, text-message-first personal assistant for life and
work). Assistant enables `message_user`, the Slack tools (`send_to_thread`,
`send_to_channel`, `add_reaction`), and `compact_in_place` with a
130k-token compaction nudge, disables `llm_one_shot`, `output_html` and `output_iframe`,
replies through `message_user` (in plain text to texts), compacts in place after 8 idle
minutes and keeps the prompt cache warm until then, and turns
notifications off. Both profiles use the
server's default model. Profiles can be edited; a non-default
profile can be deleted. Built-in profiles have `builtin: true` and start with
`user_edited: false`; Shelley refreshes them on startup until an actual user
edit sets `user_edited: true`. Unchanged saves and default selection do not
count as edits. Restore defaults resets their settings and clears that flag.
Deleted profiles and pre-existing custom profiles with the same name stay
untouched. Restoring follows the same copy-on-write rule as edits.

Texted chats go to the Assistant, a conversation with the
`Assistant` profile pinned as it (see Assistant below).

A profile also has a `voice_prompt` (trimmed, up to 4000 characters; `""`
means none): who voice calls speak as. It is not a setting: conversations
don't copy it, and a call reads the current voice prompt of the profile its
conversation names.

- `GET /api/profiles` — all profiles, default first:
  `[{"name", "default", "builtin", "user_edited", "model", "thinking_level", "tool_overrides",
  "compact_nudge_tokens", "disable_notifications", "system_prompt", "voice_prompt"}]`.
- `POST /api/profiles` — create one: `name` (trimmed; up to 64 bytes, no
  `/` or control characters, not `.` or `..`), the settings fields and
  optionally `voice_prompt` (unknown fields are a `400`); `409` if the name
  is taken.
- `PUT /api/profiles/<name>` — replace a profile's settings; the body has
  only the settings fields and optionally `voice_prompt`, which keeps its
  value when absent. Profiles can't be renamed.
- `POST /api/profiles/voice-prompt/generate` — suggest a voice prompt:
  `{"model", "system_prompt"}` → `{"voice_prompt"}`. `""` means the server's
  default model or the built-in system prompt; an unknown model is a `400`.
  A model of the same provider and account writes it from the system prompt
  alone; nothing is saved. `502` if it fails.
- `POST /api/profiles/<name>/default` — make it the default profile.
- `POST /api/profiles/<name>/restore` — restore a built-in's current shipped
  settings and voice prompt, re-enabling automatic updates. Returns the
  profile; `400` for a custom profile, `404` if missing. Default selection
  and existing conversations are unchanged.
- `DELETE /api/profiles/<name>` — `409` for the default profile.
- `GET /api/system-prompt` — the built-in template and the variables a
  template can use: `{"template", "variables": [{"name", "description"}]}`.
  Templates are rendered with `missingkey=error` and checked on save, with
  every optional variable both set and unset (outside a git repository,
  `.GitInfo` is nil); a template that fails is a `400` saying where and why,
  e.g. `Invalid system_prompt: line 2: unknown variable .Nope`.
- `POST /api/system-prompt/check` — check a template as a save would:
  `{"template"}` → `{"error": null}` or
  `{"error": {"line", "column", "message"}}`, the line and the column (in
  characters) counted from 1 and left out when unknown.

### Assistant

Texted chats (the messages integration, Slack) go to the Assistant,
whatever the `workspace` feature flag: the conversation pinned as it
(capability `assistant-pin`). `GET /api/workspace` names it as
`assistant_id` (`""` while there is none). It has the `Assistant`
profile, but a conversation with that profile that isn't pinned, such as
one an agent or a client creates, is an ordinary conversation.

- Start a new Assistant (a new thread) with `POST /api/conversations/new`
  and `"assistant": true`. It has the `Assistant` profile
  (`conversation_options.profile` may only name it) and is in no project
  (`400` otherwise). Chats go to it from then on. The old one stays an
  ordinary conversation with its history, and, while it keeps the
  profile, still answers the texts it took with `message_user`. Like any
  conversation, the new one is named after its first message.
- `PUT /api/workspace/assistant` `{"conversation_id"}` makes an existing
  conversation the Assistant (`204`): an idle, top-level, unarchived one
  in no project, not a draft, not bound to a chat, and not on a VM (`409`
  otherwise; `400` without `conversation_id`). Pinning the Assistant
  again changes nothing. Without the profile, it gets the `Assistant`
  label, keeping its settings as its own, with the tools below on and
  notifications off; its next turn starts as the Assistant's.
- Without an Assistant, a chat's first message makes one: the most recent
  texted chat's conversation that is in no project, or a new conversation
  from the `Assistant` profile. In workspace mode, Shelley makes one at
  startup. It is named `assistant` unless another conversation has that
  name.
- The tools the Assistant answers with, `message_user` for texts and the
  Slack tools for Slack, are off by default and on in the `Assistant`
  profile; like any settings, they can be turned off. Only top-level
  conversations with the profile get the texting and Slack connections
  that these tools use. A new Assistant without the profile starts from
  the default profile's settings, as its own, with these tools on and
  notifications off, labelled `Assistant` all the same.
- The Assistant can't be switched to another profile, nor, in workspace
  mode, archived or deleted (`409`); make another conversation the
  Assistant first. Earlier ones can be. Once it is archived or deleted,
  even if unarchived, there is no Assistant until one is made as above. The `Assistant` profile can't be
  the default (`409`), and no project can be named `Assistant` (`400`).
- When the Assistant changes, `/api/stream2` sends
  `{"workspace_changed": true}`.

### Shell

- `WS /api/exec-ws?cwd=` — websocket for an interactive shell session.
  `cmd=` starts a new persistent session; `term_id=` reattaches to an existing
  one and never reruns the command. `conversation_id=` records which
  conversation owns a newly spawned terminal. Client messages may be at most
  32 KiB, so the client splits long pastes into several `input` messages.
- `GET /api/terminals` — all persistent terminals, unfiltered.
  `conversation_id` is the owning conversation, or `null` for a terminal shown
  in every conversation.
- `PUT /api/terminals/<id>/scope` — move a terminal between conversations.
  Body `{"conversation_id": "<id>"}` confines it to that conversation;
  `{"conversation_id": null}` shows it in all of them. `null` is the only
  accepted spelling of global: an absent field or an empty string is a 400.
  Returns the updated terminal.
- `DELETE /api/terminals/<id>`, `POST /api/terminals/<id>/kill` — terminate a
  terminal and drop its record.

### Debug

- `GET /debug/` — index of the debug pages.
- `GET /debug/conversation-stream/history` — JSON dump of the last 100
  patch events.
