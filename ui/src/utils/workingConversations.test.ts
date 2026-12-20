import assert from "node:assert/strict";
import { test } from "node:test";
import type { ConversationWithState } from "../types";
import {
  activityMark,
  anyTaskRunning,
  conversationActivities,
  conversationActivity,
  foldedProjectMark,
  workingConversationIds,
  type ActivityMark,
} from "./workingConversations";

function conversation(
  id: string,
  parent: string | null = null,
  working = false,
  jobs = 0,
): ConversationWithState {
  return {
    conversation_id: id,
    parent_conversation_id: parent,
    working,
    running_background_jobs: jobs,
  } as ConversationWithState;
}

test("includes foreground work, own jobs, and nested work through idle ancestors", () => {
  const conversations = [
    conversation("grandchild", "idle-child", false, 1),
    conversation("root"),
    conversation("idle-child", "root"),
    conversation("working-child", "root", true),
    conversation("finished-child", "root"),
    conversation("own-job", null, false, 1),
    conversation("own-turn", null, true),
    conversation("unrelated"),
  ];
  assert.deepEqual(
    workingConversationIds(conversations),
    new Set(["root", "idle-child", "grandchild", "working-child", "own-job", "own-turn"]),
  );
});

test("stays working until the last task or subagent finishes", () => {
  const root = conversation("root", null, true, 1);
  const child = conversation("child", "root", true);
  const nested = conversation("nested", "child", false, 2);
  const conversations = [root, child, nested];
  const active = () => workingConversationIds(conversations).has("root");
  assert.equal(active(), true);
  root.working = false;
  assert.equal(active(), true);
  child.working = false;
  assert.equal(active(), true);
  root.running_background_jobs = 0;
  assert.equal(active(), true);
  nested.running_background_jobs = 1;
  assert.equal(active(), true);
  nested.running_background_jobs = 0;
  assert.deepEqual(workingConversationIds(conversations), new Set());
  nested.working = true;
  assert.equal(active(), true);
});

function judgedConversation(
  id: string,
  awaiting: string,
  fields: Partial<ConversationWithState> = {},
): ConversationWithState {
  return { ...conversation(id), awaiting, ...fields } as ConversationWithState;
}

test("without the verdict, a conversation's activity is its turn or what runs in it", () => {
  const working = new Set(["turn", "job", "parent", "asked"]);
  const activity = (c: ConversationWithState) => conversationActivity(c, working, false);
  assert.equal(activity(conversation("turn", null, true)), "turn");
  assert.equal(activity(conversation("job", null, false, 1)), "running");
  assert.equal(activity(conversation("parent")), "running");
  assert.equal(activity(conversation("idle")), null);
  // The verdict counts for nothing.
  assert.equal(activity(judgedConversation("asked", "user")), "running");
  assert.equal(activity(judgedConversation("waits", "work")), null);
});

test("the verdict says whose move a conversation is between turns", () => {
  const working = new Set(["turn", "asked", "waits", "unjudged", "sub"]);
  const activity = (c: ConversationWithState) => conversationActivity(c, working, true);
  // The user's move, whatever still runs.
  assert.equal(activity(judgedConversation("asked", "user")), null);
  // Not the user's move, even with nothing running.
  assert.equal(activity(judgedConversation("waits", "work")), "work");
  assert.equal(activity(judgedConversation("wakeup", "work")), "work");
  // A turn outranks the verdict of the one before it.
  assert.equal(activity(judgedConversation("turn", "user", { working: true })), "turn");
  // No verdict: what runs.
  assert.equal(activity(judgedConversation("unjudged", "")), "running");
  assert.equal(activity(judgedConversation("idle", "")), null);
  // A subagent the list leaves out still counts.
  assert.equal(activity(judgedConversation("idle", "", { subagents_working: 1 })), "running");
  assert.equal(activity(judgedConversation("idle", "user", { subagents_working: 1 })), null);
  assert.equal(
    activity(judgedConversation("sub", "", { parent_conversation_id: "asked" })),
    "running",
  );
  // An archived conversation waits on nothing.
  assert.equal(activity(judgedConversation("archived", "work", { archived: true })), null);
});

test("a conversation the list leaves out is busy while work runs under it", () => {
  const working = new Set(["asked", "archived-parent"]);
  for (const judged of [false, true]) {
    const activity = conversationActivities([judgedConversation("asked", "user")], working, judged);
    assert.equal(activity("archived-parent"), "running");
    assert.equal(activity("elsewhere"), null);
    // A listed conversation's verdict stands.
    assert.equal(activity("asked"), judged ? null : "running");
  }
});

test("a row marks its activity with a dot, or judged with a spinner or an hourglass", () => {
  assert.equal(activityMark(null, false), null);
  assert.equal(activityMark("turn", false), "dot");
  assert.equal(activityMark("running", false), "dot");
  assert.equal(activityMark(null, true), null);
  assert.equal(activityMark("turn", true), "spinner");
  assert.equal(activityMark("work", true), "hourglass");
  // What merely runs shows in the row's badges.
  assert.equal(activityMark("running", true), null);
});

test("a project marks its rows' work only while folded", () => {
  const rows = [conversation("idle"), conversation("busy")];
  const marks = (m: Record<string, ActivityMark>) => (id: string) => m[id] ?? null;
  assert.equal(foldedProjectMark(true, rows, marks({ busy: "dot" })), "dot");
  assert.equal(foldedProjectMark(false, rows, marks({ busy: "dot" })), null);
  assert.equal(foldedProjectMark(true, rows, marks({ elsewhere: "dot" })), null);
  assert.equal(foldedProjectMark(true, [], marks({ busy: "dot" })), null);
  // A turn's spinner outranks the hourglass.
  assert.equal(foldedProjectMark(true, rows, marks({ idle: "hourglass" })), "hourglass");
  assert.equal(
    foldedProjectMark(true, rows, marks({ idle: "hourglass", busy: "spinner" })),
    "spinner",
  );
});

test("a task runs while any conversation works or any action runs", () => {
  const idle = conversation("idle");
  const done = { status: "succeeded" };
  for (const judged of [false, true]) {
    assert.equal(anyTaskRunning([idle], [done], judged), false);
    assert.equal(anyTaskRunning([], [], judged), false);
    assert.equal(anyTaskRunning([idle, conversation("assistant", null, true)], [], judged), true);
    assert.equal(anyTaskRunning([idle, conversation("sub", "idle", true)], [], judged), true);
    assert.equal(anyTaskRunning([conversation("job", null, false, 1)], [], judged), true);
    assert.equal(anyTaskRunning([idle], [done, { status: "running" }], judged), true);
    // A subagent whose parent the list leaves out.
    assert.equal(anyTaskRunning([conversation("sub", "gone", true)], [], judged), true);
  }
});

test("judged, a task runs while any conversation isn't its user's move", () => {
  const sub = conversation("sub", "asked", true);
  assert.equal(anyTaskRunning([judgedConversation("asked", "user"), sub], [], false), true);
  assert.equal(anyTaskRunning([judgedConversation("asked", "user"), sub], [], true), false);
  assert.equal(
    anyTaskRunning([judgedConversation("asked", "user", { running_background_jobs: 1 })], [], true),
    false,
  );
  assert.equal(anyTaskRunning([judgedConversation("waits", "work")], [], true), true);
  assert.equal(anyTaskRunning([judgedConversation("waits", "work")], [], false), false);
});
