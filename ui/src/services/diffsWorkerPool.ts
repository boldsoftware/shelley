// Framework-agnostic configuration + singleton accessor for the @pierre/diffs
// syntax-highlighting worker pool.
//
// React wires this up via <WorkerPoolContextProvider> in App.tsx (which calls
// getOrCreateWorkerPoolSingleton under the hood). The Vue world has no such
// provider, so its PatchTool drives the FileDiff renderer with the same shared
// singleton directly (see vue/composables/fileDiffInstance.ts). Keeping the
// pool/highlighter options here means both worlds share the same highlighter
// setup and run tokenization off the main thread.
import type { SupportedLanguages } from "@pierre/diffs";
import { getOrCreateWorkerPoolSingleton, type WorkerPoolManager } from "@pierre/diffs/worker";

// The worker bundle's URL, which carries a content hash (scripts/build.js).
declare const __DIFFS_WORKER_URL__: string;

// Workers run shiki/TextMate tokenization off the main thread so large
// conversations (hundreds of diffs) don't freeze the UI while highlighting.
export const diffsPoolOptions = {
  workerFactory: () => new Worker(__DIFFS_WORKER_URL__),
};

// No languages are preloaded: @pierre/diffs loads each diff's grammar on
// first use. Preloading the common set made the first diff to scroll into
// view resolve dozens of grammars at once, stalling the scroll. Fenced code
// inside markdown diffs highlights only once a worker has loaded that
// fence's language for some other diff.
export const diffsHighlighterOptions = {
  langs: [] as SupportedLanguages[],
};

// getDiffsWorkerPool returns the process-wide WorkerPoolManager singleton,
// creating it (and its workers) on first use. Returns undefined in non-browser
// contexts (no window), matching React's provider behavior.
export function getDiffsWorkerPool(): WorkerPoolManager | undefined {
  if (typeof window === "undefined") return undefined;
  return getOrCreateWorkerPoolSingleton({
    poolOptions: diffsPoolOptions,
    highlighterOptions: diffsHighlighterOptions,
  });
}
