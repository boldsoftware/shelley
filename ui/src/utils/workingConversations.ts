import type { ConversationWithState } from "../types";

// A conversation's own work: its turn, or a background job it started.
const ownWork = (c: ConversationWithState) => c.working || c.running_background_jobs > 0;

// The conversations in which work runs: their own, or a subagent's at any
// depth. What an idle conversation allows (a move, a model switch) asks this.
export function workingConversationIds(conversations: ConversationWithState[]): Set<string> {
  const parents = new Map(conversations.map((c) => [c.conversation_id, c.parent_conversation_id]));
  const working = new Set<string>();
  for (const conversation of conversations) {
    if (!ownWork(conversation)) continue;
    let id: string | null | undefined = conversation.conversation_id;
    while (id && !working.has(id)) {
      working.add(id);
      id = parents.get(id);
    }
  }
  return working;
}

// Why a conversation isn't its user's move:
//   turn:    its agent's turn runs;
//   work:    between turns, its agent expects to carry on by itself (a
//            subagent, a job, a wakeup it scheduled);
//   running: work it started still runs.
// What the UI shows of a conversation asks this.
export type Activity = "turn" | "work" | "running";

// judged takes the server's verdict (`awaiting`) between turns: "user" is the
// user's move whatever still runs, "work" isn't even with nothing running.
// Without a verdict (a subagent, a failed turn, one the model didn't judge),
// and without judged, it's whether work runs: working is
// workingConversationIds' set, which misses a subagent the list leaves out
// (archived, or past its end), so judged counts the server's too.
export function conversationActivity(
  conversation: ConversationWithState,
  working: Set<string>,
  judged: boolean,
): Activity | null {
  if (conversation.working) return "turn";
  if (judged && conversation.awaiting === "user") return null;
  if (judged && conversation.awaiting === "work" && !conversation.archived) return "work";
  const runs =
    working.has(conversation.conversation_id) || (judged && conversation.subagents_working > 0);
  return runs ? "running" : null;
}

// Each conversation's activity by id. One the list leaves out (archived, or
// past its end) has no verdict to take: it's whether work runs under it.
export function conversationActivities(
  conversations: ConversationWithState[],
  working: Set<string>,
  judged: boolean,
): (id: string) => Activity | null {
  const listed = new Map(
    conversations.map((c) => [c.conversation_id, conversationActivity(c, working, judged)]),
  );
  return (id) => (listed.has(id) ? listed.get(id)! : working.has(id) ? "running" : null);
}

// How a row marks its activity. Judged, a spinner is its turn and an
// hourglass the agent's own work, and what merely runs shows in the row's
// job and subagent badges alone; otherwise a dot is any of it.
export type ActivityMark = "dot" | "spinner" | "hourglass";

export function activityMark(activity: Activity | null, judged: boolean): ActivityMark | null {
  if (!judged) return activity && "dot";
  if (activity === "turn") return "spinner";
  return activity === "work" ? "hourglass" : null;
}

// A folded project marks the work its hidden rows would show; unfolded, the
// rows show it themselves.
export function foldedProjectMark(
  folded: boolean,
  rows: { conversation_id: string }[],
  mark: (id: string) => ActivityMark | null,
): ActivityMark | null {
  if (!folded) return null;
  let found: ActivityMark | null = null;
  for (const row of rows) {
    const m = mark(row.conversation_id);
    if (m && m !== "hourglass") return m;
    found ??= m;
  }
  return found;
}

// Workspace mode's favicon dot: any conversation working as the nav shows it
// (the Assistant and subagents included), or any project action running.
// Judged, a subagent's work is its parent's to wait on or not, if the list
// has its parent.
export function anyTaskRunning(
  conversations: ConversationWithState[],
  runs: { status: string }[],
  judged: boolean,
): boolean {
  return (
    (judged ? anyJudgedBusy(conversations) : conversations.some(ownWork)) ||
    runs.some((run) => run.status === "running")
  );
}

function anyJudgedBusy(conversations: ConversationWithState[]): boolean {
  const working = workingConversationIds(conversations);
  const listed = new Set(conversations.map((c) => c.conversation_id));
  return conversations.some(
    (c) =>
      !(c.parent_conversation_id && listed.has(c.parent_conversation_id)) &&
      conversationActivity(c, working, true) !== null,
  );
}
