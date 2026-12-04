import assert from "node:assert/strict";
import { test } from "node:test";
import { ATTENTION_IDLE_MS, startTurnSeen } from "./turnSeen";

function setup() {
  const target = new EventTarget();
  const doc = { visibilityState: "visible" as DocumentVisibilityState, hasFocus: () => focused };
  let focused = true;
  let shown: string | null = "a";
  const rendered = new Map([["a", 7]]);
  const listeners = new Map<string, () => void>();
  const posts: string[] = [];
  const seen = startTurnSeen({
    shown: () => shown,
    rendered: (id) => rendered.get(id) ?? -1,
    subscribe: (id, cb) => {
      listeners.set(id, cb);
      return () => listeners.delete(id);
    },
    post: (id, seq) => posts.push(`${id}@${seq}`),
    target,
    doc,
  });
  const fire = (event: string, init: object = {}) =>
    target.dispatchEvent(Object.assign(new Event(event), init));
  const take = () => posts.splice(0);
  return {
    seen,
    fire,
    take,
    doc,
    rendered,
    listeners,
    show: (id: string | null) => {
      shown = id;
      seen.shownChanged();
    },
    focus: (f: boolean) => {
      focused = f;
      fire(f ? "focus" : "blur");
    },
  };
}

test("a turn end is seen only while attended", (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const { seen, fire, take, focus } = setup();
  seen.turnEnded("a", 7);
  assert.deepEqual(take(), [], "no interaction yet");
  fire("scroll");
  fire("pointermove");
  assert.deepEqual(take(), [], "the page scrolled, moving content under the pointer");
  fire("pointermove", { movementX: 1 });
  assert.deepEqual(take(), ["a@7"], "starting to attend sees the shown conversation");
  seen.turnEnded("a", 7);
  seen.turnEnded("b", 7);
  assert.deepEqual(take(), ["a@7"], "only the shown conversation");
  fire("keydown");
  assert.deepEqual(take(), [], "already attending");
  t.mock.timers.tick(ATTENTION_IDLE_MS);
  seen.turnEnded("a", 7);
  assert.deepEqual(take(), [], "idle");
  fire("wheel");
  assert.deepEqual(take(), ["a@7"], "back from idle");
  focus(false);
  seen.turnEnded("a", 7);
  assert.deepEqual(take(), [], "unfocused");
  focus(true);
  assert.deepEqual(take(), ["a@7"], "focusing the window is interaction");
});

test("hiding the page stops attention; showing it again is not interaction", (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const { seen, fire, take, doc } = setup();
  fire("pointerdown");
  take();
  doc.visibilityState = "hidden";
  fire("visibilitychange");
  seen.turnEnded("a", 7);
  assert.deepEqual(take(), []);
  doc.visibilityState = "visible";
  fire("visibilitychange");
  assert.deepEqual(take(), ["a@7"], "recent interaction");
});

test("opening a conversation sees it once its messages render", (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const { fire, take, show, rendered, listeners } = setup();
  fire("touchstart");
  take();
  show("b");
  assert.deepEqual(take(), [], "not rendered yet");
  rendered.set("b", 3);
  listeners.get("b")!();
  assert.deepEqual(take(), ["b@3"]);
  assert.equal(listeners.size, 0);
  show("a");
  assert.deepEqual(take(), ["a@7"]);
  show(null);
  assert.deepEqual(take(), []);
});

test("stop removes listeners", (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const { seen, fire, take, show } = setup();
  show("c");
  seen.stop();
  fire("pointerdown");
  assert.deepEqual(take(), []);
});

test("a turn end is seen once its messages render", (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const { seen, fire, take, rendered, listeners, show } = setup();
  fire("keydown");
  take();
  seen.turnEnded("a", 9);
  assert.deepEqual(take(), [], "the turn end streamed ahead of its messages");
  rendered.set("a", 8);
  listeners.get("a")!();
  assert.deepEqual(take(), []);
  rendered.set("a", 10);
  listeners.get("a")!();
  assert.deepEqual(take(), ["a@10"]);
  assert.equal(listeners.size, 0);
  seen.turnEnded("a", 11);
  rendered.set("b", 1);
  show("b");
  assert.deepEqual(take(), ["b@1"], "opening another conversation stops waiting");
  assert.equal(listeners.size, 0);
});
