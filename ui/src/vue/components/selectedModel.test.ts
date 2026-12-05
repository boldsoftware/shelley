// Unit tests for pickReadyModel (composer + rebase-action model seeding).
// Run with: tsx src/vue/components/selectedModel.test.ts
import { currentModelId, pickInitialModel, pickReadyModel } from "./selectedModel";

let passed = 0;
let failed = 0;
const failures: string[] = [];
function check(name: string, cond: boolean, detail?: unknown) {
  if (cond) {
    passed++;
  } else {
    failed++;
    failures.push(`✗ ${name}${detail !== undefined ? `\n   ${JSON.stringify(detail)}` : ""}`);
  }
}

type M = { id: string; ready: boolean; aliases?: string[] };
const models: M[] = [
  { id: "stale", ready: false },
  { id: "server-default", ready: true },
  { id: "other", ready: true },
];

function withDefault(id: string | undefined, fn: () => void) {
  (globalThis as { window?: unknown }).window = { __SHELLEY_INIT__: { default_model: id } };
  fn();
}

withDefault("server-default", () => {
  check("ready preference wins", pickReadyModel(models, "other") === "other");
  check(
    "unready preference falls back to server default",
    pickReadyModel(models, "stale") === "server-default",
  );
  check(
    "unknown preference falls back to server default",
    pickReadyModel(models, "gone") === "server-default",
  );
  check("no preference uses server default", pickReadyModel(models) === "server-default");
  check("empty catalog yields no model", pickReadyModel([], "other") === "");
  check("no ready models yields no model", pickReadyModel([{ id: "stale", ready: false }]) === "");
});

withDefault("not-ready-default", () => {
  check(
    "unready server default falls through to first ready model",
    pickReadyModel([{ id: "not-ready-default", ready: false }, ...models]) === "server-default",
  );
});

withDefault(undefined, () => {
  check(
    "absent server default uses first ready model",
    pickReadyModel(models) === "server-default",
  );
});

const saved = "provider:YQ:bQ";
check("rebase requires a listed ready saved route", pickReadyModel(models, saved) === "");
check(
  "rebase retains a listed saved route",
  pickReadyModel([{ id: saved, ready: true }], saved) === saved,
);
check("known account permits an unlisted route", pickReadyModel([], saved, ["a"]) === saved);
check("removed account does not switch to another model", pickReadyModel(models, saved, []) === "");

// Falling back would silently move a conversation off the user's ChatGPT plan.
const plan = "chatgpt:0123456789abcdef0123456789abcdef:Z3B0";
check(
  "signed-out ChatGPT plan does not switch to another model",
  pickReadyModel(models, plan, []) === "",
);
check(
  "signed-in ChatGPT plan is kept",
  pickReadyModel([...models, { id: plan, ready: true }], plan, []) === plan,
);

// A model's former ID, saved by a conversation or the last pick, finds it.
const renamed: M[] = [
  { id: "claude-opus-5.5", ready: true, aliases: ["claude-opus-5.5@llm", "shared@llm"] },
  { id: "shared@llm", ready: true },
];
check(
  "former ID maps to the current one",
  currentModelId(renamed, "claude-opus-5.5@llm") === "claude-opus-5.5",
);
check("current ID wins over an alias", currentModelId(renamed, "shared@llm") === "shared@llm");
check("unknown ID is kept", currentModelId(renamed, "gone") === "gone");
withDefault("shared@llm", () => {
  check(
    "former ID preference keeps its model",
    pickReadyModel(renamed, "claude-opus-5.5@llm") === "claude-opus-5.5",
  );
});

withDefault("server-default", () => {
  check(
    "incomplete catalog selects available model for new user",
    pickInitialModel(models, undefined, true) === "server-default",
  );
  check(
    "incomplete catalog retains missing saved selection",
    pickInitialModel(models, "gone", true) === "gone",
  );
  check(
    "incomplete catalog resolves saved alias",
    pickInitialModel(renamed, "claude-opus-5.5@llm", true) === "claude-opus-5.5",
  );
  check(
    "incomplete catalog retains saved provider",
    pickInitialModel(models, saved, true) === saved,
  );
});

console.log(`selectedModel: ${passed} passed, ${failed} failed`);
if (failed > 0) {
  console.error(failures.join("\n"));
  process.exit(1);
}
