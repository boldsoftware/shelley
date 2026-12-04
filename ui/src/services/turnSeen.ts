/** How long after the last interaction the user still attends the page. */
export const ATTENTION_IDLE_MS = 2 * 60_000;

// Interaction by hand. Not scroll, nor an element's focus: the page makes those
// itself, e.g. following a reply as it streams in.
const INPUT_EVENTS = ["pointerdown", "pointermove", "keydown", "wheel", "touchstart", "focus"];

export interface TurnSeenOptions {
  /** The conversation on screen, if any. */
  shown: () => string | null;
  /** The highest sequence_id rendered of a conversation, <= 0 for none. */
  rendered: (id: string) => number;
  /** Calls cb whenever id's rendered messages change; returns an unsubscribe. */
  subscribe: (id: string, cb: () => void) => () => void;
  /** Tells the server the user saw id through seq. */
  post: (id: string, seq: number) => void;
  target?: EventTarget;
  doc?: Pick<Document, "visibilityState" | "hasFocus">;
  now?: () => number;
}

/**
 * Tells the server the user saw the conversation on screen, so it skips (or
 * clears) the turn end's pushes: when its turn ends, when they start to
 * attend it, and when it opens. They attend it while the page is visible and
 * focused and they interacted with it in the last ATTENTION_IDLE_MS. See "Turn seen"
 * in API.md.
 */
export function startTurnSeen({
  shown,
  rendered,
  subscribe,
  post,
  target = window,
  doc = document,
  now = Date.now,
}: TurnSeenOptions) {
  let lastActivity = -Infinity;
  let attending = false;
  const attended = () =>
    doc.visibilityState === "visible" && doc.hasFocus() && now() - lastActivity < ATTENTION_IDLE_MS;
  const see = () => {
    const id = shown();
    const seq = id ? rendered(id) : 0;
    if (id && seq > 0 && attended()) post(id, seq);
  };
  const update = (activity: boolean) => {
    const before = attending && now() - lastActivity < ATTENTION_IDLE_MS;
    if (activity) lastActivity = now();
    attending = attended();
    if (attending && !before) see();
  };
  const onActivity = (e: Event) => {
    if (e.type === "focus" && e.target !== target) return;
    // Browsers move the pointer over content that moves under it.
    const move = e as Partial<PointerEvent>;
    if (e.type === "pointermove" && !move.movementX && !move.movementY) return;
    update(true);
  };
  const onChange = () => update(false);
  const options = { capture: true, passive: true };
  for (const event of INPUT_EVENTS) target.addEventListener(event, onActivity, options);
  target.addEventListener("blur", onChange, options);
  target.addEventListener("visibilitychange", onChange, options);
  let unsubscribe = () => {};
  // Sees id once it renders through seq, if it is still shown then.
  const seeThrough = (id: string, seq: number) => {
    unsubscribe();
    unsubscribe = () => {};
    if (rendered(id) >= seq) {
      see();
      return;
    }
    unsubscribe = subscribe(id, () => {
      if (rendered(id) < seq) return;
      unsubscribe();
      unsubscribe = () => {};
      if (id === shown()) see();
    });
  };
  return {
    /** id's turn ended (an agent_done notification event) at seq. */
    turnEnded(id: string, seq: number) {
      if (id === shown()) seeThrough(id, seq);
    },
    /** shown() changed: see the new one once its messages render. */
    shownChanged() {
      const id = shown();
      if (id) seeThrough(id, 1);
      else unsubscribe();
    },
    stop() {
      unsubscribe();
      for (const event of INPUT_EVENTS) target.removeEventListener(event, onActivity, options);
      target.removeEventListener("blur", onChange, options);
      target.removeEventListener("visibilitychange", onChange, options);
    },
  };
}
