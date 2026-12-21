// Vue port of @pierre/diffs' React useFileDiffInstance hook.
//
// The React world renders diffs with <PatchDiff>/<MultiFileDiff>, which under
// the hood instantiate the framework-agnostic FileDiff renderer and hand it the
// shared WorkerPoolManager. When a pool is present, FileDiff tokenizes off the
// main thread and re-renders when the worker returns; without a pool it falls
// back to synchronous shiki highlighting on the main thread.
//
// The original Vue port used @pierre/diffs/ssr (preloadPatchDiff/
// preloadDiffHTML), which ALWAYS runs synchronous WASM tokenization on the main
// thread. In a large conversation (hundreds of diffs) that blocked the main
// thread for seconds in one unbroken task, freezing paint and the loading
// spinner. This composable restores parity with React: drive FileDiff directly
// with the shared worker pool so highlighting happens off-thread.
import { onBeforeUnmount, ref, watch, type Ref } from "vue";
import {
  FileDiff,
  DIFFS_TAG_NAME,
  type FileDiffMetadata,
  type FileDiffOptions,
} from "@pierre/diffs";
import { getDiffsWorkerPool } from "../../services/diffsWorkerPool";

// Start at most one visible diff per frame after scrolling settles.
const pendingHighlights = new Set<() => void>();
let scrollTimer: number | undefined;
let frame: number | undefined;

function scheduleHighlight() {
  if (scrollTimer === undefined && frame === undefined && pendingHighlights.size) {
    frame = requestAnimationFrame(highlightNext);
  }
}

function highlightNext() {
  frame = undefined;
  if (scrollTimer !== undefined) return;
  const next = pendingHighlights.values().next().value;
  if (!next) return;
  pendingHighlights.delete(next);
  next();
  scheduleHighlight();
}

if (typeof window !== "undefined") {
  window.addEventListener(
    "scroll",
    (event) => {
      if (!(event.target instanceof Element && event.target.matches(".messages-container"))) return;
      window.clearTimeout(scrollTimer);
      scrollTimer = window.setTimeout(() => {
        scrollTimer = undefined;
        scheduleHighlight();
      }, 150);
    },
    { capture: true, passive: true },
  );
}

// Importing FileDiff from @pierre/diffs registers the <diffs-container> custom
// element as a side effect (see components/web-components.ts). We create that
// element imperatively rather than in a Vue template so Vue never needs an
// isCustomElement compiler override.

export interface FileDiffInputs {
  fileDiff: FileDiffMetadata;
  options: FileDiffOptions<undefined, undefined>;
}

// useFileDiffInstance manages a FileDiff renderer bound to a host element.
// Pass a host element ref (a plain <div>) and a getter for the current
// fileDiff + options; the composable creates a <diffs-container> inside the
// host, hydrates a FileDiff instance against the shared worker pool, and
// re-renders whenever the inputs change.
export function useFileDiffInstance(
  hostEl: Ref<HTMLElement | null>,
  getInputs: () => FileDiffInputs | null,
) {
  let instance: FileDiff<undefined> | null = null;
  let container: HTMLElement | null = null;
  // True once the hydrated diff has actually laid out to a non-zero height.
  // Callers use this to drop a height placeholder, so it must not flip on
  // hydrate() alone: hydrate only starts worker tokenization and returns with
  // the container still empty. Dropping the placeholder then collapses the host
  // to zero until the real height arrives, and WebKit does not restore the
  // scroll offset across such a collapse (Chromium's scroll anchoring does),
  // which is what broke autoscroll on Safari as diffs streamed by. Waiting for
  // real layout keeps the host's height monotonic.
  const rendered = ref(false);
  // Watches the container for its first non-zero layout. Disconnected as soon
  // as that happens (and on teardown) so an idle observer isn't left attached
  // to every diff in a long conversation.
  let layoutObserver: ResizeObserver | null = null;
  let visibility: IntersectionObserver | null = null;

  function stopLayoutObserver() {
    layoutObserver?.disconnect();
    layoutObserver = null;
  }

  // Flip `rendered` once the container reports a real height. ResizeObserver is
  // the right signal because the height arrives asynchronously from the worker
  // and there is no FileDiff callback for "the diff is on screen".
  //
  // A diff with no hunks is the exception: FileDiff renders neither code nor
  // (with disableFileHeader) a header, so the container stays 0px forever and
  // waiting on layout would strand the placeholder at its estimated height.
  // A no-op patch produces exactly that, so resolve it up front.
  function watchForLayout(inputs: FileDiffInputs, target: HTMLElement) {
    stopLayoutObserver();
    if (inputs.fileDiff.hunks.length === 0 || typeof ResizeObserver === "undefined") {
      // Nothing will ever lay out (or, under jsdom, nothing observes it).
      rendered.value = true;
      return;
    }
    layoutObserver = new ResizeObserver((entries) => {
      if (!entries.some((entry) => entry.contentRect.height > 0)) return;
      rendered.value = true;
      stopLayoutObserver();
    });
    layoutObserver.observe(target);
  }

  function teardown() {
    visibility?.disconnect();
    visibility = null;
    pendingHighlights.delete(highlight);
    stopLayoutObserver();
    if (instance) {
      instance.cleanUp();
      instance = null;
    }
    if (container) {
      container.remove();
      container = null;
    }
    rendered.value = false;
  }

  function highlight() {
    visibility?.disconnect();
    visibility = null;
    const inputs = getInputs();
    if (inputs && instance) instance.render({ forceRender: true, fileDiff: inputs.fileDiff });
  }

  function displayDiff(fileDiff: FileDiffMetadata): FileDiffMetadata {
    // Don't cache the plain pass under the highlighted diff's key.
    return visibility ? { ...fileDiff, lang: "text", cacheKey: undefined } : fileDiff;
  }

  function mount(inputs: FileDiffInputs) {
    const host = hostEl.value;
    if (!host) return;
    // Fresh container per (re)mount, mirroring React's ref lifecycle where a
    // new <diffs-container> is created when the node mounts.
    container = document.createElement(DIFFS_TAG_NAME);
    host.appendChild(container);
    // isContainerManaged = true: the framework owns the container element, so
    // FileDiff won't remove it on cleanUp (we remove it ourselves in teardown).
    instance = new FileDiff<undefined>(inputs.options, getDiffsWorkerPool(), true);
    // Render the lines immediately, but only colour diffs the reader stops on.
    if (inputs.fileDiff.hunks.length && typeof IntersectionObserver !== "undefined") {
      visibility = new IntersectionObserver((entries, observer) => {
        if (observer !== visibility) return;
        if (entries[entries.length - 1]?.isIntersecting) {
          pendingHighlights.add(highlight);
          scheduleHighlight();
        } else {
          pendingHighlights.delete(highlight);
        }
      });
      visibility.observe(host);
    }
    instance.hydrate({ fileDiff: displayDiff(inputs.fileDiff), fileContainer: container });
    watchForLayout(inputs, container);
  }

  // Track both the host element and the inputs: the host is rendered behind a
  // v-if (collapsed/incomplete sections have no host yet), so it can appear or
  // disappear independently of the diff data. flush: "post" ensures the host
  // ref reflects the latest DOM before we (re)mount.
  watch(
    [hostEl, () => getInputs()] as const,
    ([host, inputs]) => {
      if (!inputs || !host) {
        teardown();
        return;
      }
      // A replaced host element (e.g. re-keyed by the caller) needs a fresh
      // instance: the old <diffs-container> left with the old host, and a new
      // FileDiff also starts without a render cache, so it draws the new
      // fileDiff synchronously instead of first repainting the previous one.
      if (instance && container && container.parentElement !== host) teardown();
      if (!instance) {
        mount(inputs);
        return;
      }
      // Existing instance: update options + re-render with the new fileDiff.
      instance.setOptions(inputs.options);
      instance.render({ forceRender: true, fileDiff: displayDiff(inputs.fileDiff) });
    },
    { immediate: true, flush: "post" },
  );

  onBeforeUnmount(teardown);

  return { rendered };
}
