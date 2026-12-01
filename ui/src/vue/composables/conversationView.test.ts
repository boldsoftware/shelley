export {};

// The Brevity toggle. Every conversation offers "all" messages plus one
// trimmed-down view: end of turn, or the chat only when the agent talks through
// message_user. Run via `pnpm test` (see scripts/run-tests.mjs).

import assert from "node:assert/strict";
import { test } from "node:test";
import { ref } from "vue";

const store = new Map<string, string>();
Object.defineProperty(globalThis, "localStorage", {
  value: {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => void store.set(k, v),
  },
  configurable: true,
});

const { useConversationView } = await import("./conversationView");

test("a plain conversation toggles between all messages and end of turn", () => {
  const view = useConversationView(ref(false));
  view.setConversationViewMode("all");
  assert.equal(view.conversationViewMode.value, "all");
  assert.equal(view.nextViewMode.value, "end-of-turn");
  view.toggleConversationViewMode();
  assert.equal(view.conversationViewMode.value, "end-of-turn");
  assert.equal(store.get("shelley-conversation-view"), "end-of-turn");
  assert.equal(view.nextViewMode.value, "all");
  view.toggleConversationViewMode();
  assert.equal(view.conversationViewMode.value, "all");
});

test("a message_user conversation toggles between all and the chat only", () => {
  const view = useConversationView(ref(true));
  view.setConversationViewMode("brief");
  assert.equal(view.conversationViewMode.value, "brief");
  assert.equal(view.nextViewMode.value, "all");
  view.toggleConversationViewMode();
  assert.equal(view.conversationViewMode.value, "all");
  assert.equal(store.get("shelley-message-user-view"), "all");
  assert.equal(view.nextViewMode.value, "brief");
  view.toggleConversationViewMode();
  assert.equal(view.conversationViewMode.value, "brief");
  assert.equal(store.get("shelley-message-user-view"), "brief");
});

test("the two settings stay apart", () => {
  const plain = useConversationView(ref(false));
  plain.setConversationViewMode("all");
  const chatty = useConversationView(ref(true));
  chatty.setConversationViewMode("brief");
  chatty.toggleConversationViewMode();
  assert.equal(chatty.conversationViewMode.value, "all");
  assert.equal(plain.conversationViewMode.value, "all");
  assert.equal(store.get("shelley-conversation-view"), "all", "plain setting untouched");
});

test("a conversation ignores the view it does not offer", () => {
  const plain = useConversationView(ref(false));
  plain.setConversationViewMode("all");
  plain.setConversationViewMode("brief");
  assert.equal(plain.conversationViewMode.value, "all");
  const chatty = useConversationView(ref(true));
  chatty.setConversationViewMode("brief");
  chatty.setConversationViewMode("end-of-turn");
  assert.equal(chatty.conversationViewMode.value, "brief");
});
