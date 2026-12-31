<template>
  <div v-if="isOpen" v-show="!suspended" class="diff-viewer-overlay" @click.self="emit('close')">
    <section ref="dialog" class="chat-graph" role="dialog" aria-modal="true" aria-label="Changes from this chat" tabindex="-1">
      <header>
        <h2 class="branch-heading">Changes<span> from this chat</span></h2>
        <button type="button" class="all-git" title="Open the repository Git graph" @click="emit('open-git-graph')">
          See all Git activity <span aria-hidden="true">→</span>
        </button>
        <button type="button" class="refresh-graph" aria-label="Refresh graph" title="Refresh graph"
          :disabled="busy" :aria-busy="busy" @click="loadGraph('refresh')">
          <i class="pi pi-refresh" :class="{ 'pi-spin': busy }" aria-hidden="true" />
        </button>
        <button type="button" aria-label="Close" @click="emit('close')">×</button>
      </header>
      <p v-if="error" class="status" role="alert">{{ error }}</p>
      <p v-else-if="!snapshot" class="status">Building the graph…</p>
      <p v-else-if="!snapshot.graphs?.length && !snapshot.working?.length && !snapshot.investigation && !snapshot.latestChecks?.length && !snapshot.checks?.length && !snapshot.narrativeState" class="status">No Git changes are linked to this chat yet.</p>
      <template v-if="snapshot">
        <p v-if="snapshot.narrativeState === 'failed'" class="annotation-state" role="status">Couldn’t load chat excerpts.</p>
        <p v-else-if="!snapshot.graphs?.length && !snapshot.investigation && snapshot.narrativeState === 'writing'" class="annotation-state" role="status">Finding relevant messages…</p>
        <template v-for="(section, index) in sections" :key="index">
          <h3 v-if="index && section.repos.length" class="earlier">Earlier work in this chat</h3>
          <section v-if="section.trees.length" class="working-branches" aria-label="Checkout branches">
            <p v-if="!index && working[0]?.workspaceOnly" class="checkout-note">No edits or commits linked here. Files may be from other work.</p>
            <h3 v-if="index && graphs.length" class="earlier">{{ section.trees.length === 1 ? (section.trees[0].worktree ? 'Other worktree' : 'Other checkout') : 'Other checkouts' }}</h3>
            <ChatCheckout v-for="tree in section.trees" :key="tree.gitRoot" :tree="tree" :label="checkoutLabel(tree)"
              :latest="!index" :status="index ? undefined : tipStatus" :standalone="!graphs.length"
              @diff="openTip(tree)" @working="reviewWorking(tree)" />
            <p v-if="index && graphs.length && section.trees.some(t => !t.comparison)" class="checkout-note">These checkouts may include edits made outside this chat.</p>
            <p v-if="!graphs.length && !index" class="checkout-note">No commits linked to this chat yet.</p>
          </section>
          <GraphChecks v-if="!index && snapshot.latestChecks?.length" :checks="latestChecks" class="other-checks"
            label="Latest checks in chat" @jump="emit('jump', $event.id, $event)" />
          <details v-if="!index && earlierBuilds.length" class="check-summary">
            <summary>Earlier builds ({{ earlierBuilds.length }})</summary>
            <GraphChecks :checks="earlierBuilds" label="Builds" @jump="emit('jump', $event.id, $event)" />
          </details>
          <div v-for="g in section.repos" :key="g.gitRoot">
            <h3 v-if="graphs.length > 1 && (index || !working.length)" :title="g.gitRoot">{{ g.gitRoot.split('/').pop() }}</h3>
            <ChatBranches :tip="!index && working[0]?.anchor && working[0].graphRoot === g.gitRoot ? working[0] : undefined" :earlier="!!index" :groups="g.problems" :target="g.target"
              @jump="(id, source) => emit('jump', id, source)"
              @diff="(rows, i) => emit('open-diff', working[0]?.graphRoot === g.gitRoot && working[0].head === rows[i].oid ? working[0].gitRoot : g.gitRoot, rows, i)">
              <template #checkout="{ oid }">
                <div v-for="tree in g.checkouts.filter(t => t !== working[0] && (t.amendments?.[0]?.oid ?? t.anchor) === oid)"
                  :key="tree.gitRoot" class="branch-checkout" :title="tree.gitRoot">
                  <span v-if="tree.worktree" class="worktree-label">{{ checkoutLabel(tree) }}</span>
                  <button v-if="tree.files" type="button" @click="reviewWorking(tree)">
                    {{ tree.files }} uncommitted {{ tree.files === 1 ? 'file' : 'files' }} ›
                  </button>
                  <p v-if="tree.historyNotice" class="history-notice">{{ tree.historyNotice }}</p>
                  <button v-if="tree.tipAncestor" type="button" @click="openTip(tree)">
                    {{ tree.subject }} <code>Tip {{ tree.head.slice(0, 8) }}</code>
                  </button>
                </div>
              </template>
            </ChatBranches>
          </div>
        </template>
        <section v-if="snapshot.investigation?.length" class="investigation">
          <h3>Investigation</h3>
          <button type="button" class="finding" @click="emit('jump', snapshot.investigation[0].id)">{{ snapshot.investigation[0].text }}&nbsp;↗</button>
          <details v-if="snapshot.investigation.length > 1" :open="!graphs.length">
            <summary>{{ snapshot.investigation.length - 1 }} more {{ snapshot.investigation.length === 2 ? 'finding' : 'findings' }}</summary>
            <button v-for="finding in snapshot.investigation.slice(1)" :key="finding.id + finding.text"
              type="button" class="finding" @click="emit('jump', finding.id)">{{ finding.text }}&nbsp;↗</button>
          </details>
        </section>
        <details v-if="snapshot.checks && (snapshot.checks.length > 3 || repeatedFailure)" class="check-summary">
          <summary v-if="repeatedFailure"><span class="failed">{{ repeatedFailure }} · {{ failures }} failures</span> · No linked commit</summary>
          <summary v-else>{{ snapshot.checks.length }} unlinked checks · <span :class="{failed: failures}">{{ failures ? failures + ' failed' : snapshot.checks.some(c => c.note) ? 'incomplete results' : 'all passed' }}</span></summary>
          <GraphChecks :checks="snapshot.checks" label="Checks without a linked commit" @jump="emit('jump', $event.id, $event)" />
        </details>
        <GraphChecks v-else-if="snapshot.checks?.length" :checks="snapshot.checks" class="other-checks"
          label="Checks without a linked commit" @jump="emit('jump', $event.id, $event)" />
      </template>
      <p v-if="snapshot?.notice || snapshot?.unresolved" class="status">{{ snapshot.notice || 'Some changes could not be attributed.' }}</p>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, watch } from "vue";
import ChatCheckout, { type WorkingTree } from "./ChatCheckout.vue";
import ChatBranches from "./ChatBranches.vue";
import { checkoutHistory, graphChapters, withAmendments } from "./chatGraphGroups";
import GraphChecks from "./GraphChecks.vue";
import type { GraphCommit, GraphLabel, GraphSource } from "./chatGraphLanes";

type Graph = { gitRoot: string; target: string; commits: GraphCommit[] };
type Investigation = NonNullable<GraphCommit["result"]>[];
type Snapshot = { graphs: Graph[]; latestChecks?: GraphCommit["checks"]; checks?: GraphCommit["checks"]; investigation?: Investigation; working?: WorkingTree[]; narrativeState?: string; notice?: string; unresolved: number; version: string };
const props = defineProps<{ conversationId?: string; isOpen: boolean; suspended?: boolean }>();
const emit = defineEmits<{ close: []; jump: [id: string, source?: GraphSource]; "open-git-graph": []; "open-diff": [root: string, commits: GraphLabel[], index: number] }>();
const snapshot = shallowRef<Snapshot | null>(null);
const error = ref("");
const refreshing = ref(false);
const busy = computed(() => refreshing.value || snapshot.value?.narrativeState === "writing");
const dialog = ref<HTMLElement>();
const working = computed(() => snapshot.value?.working ?? []);
const graphs = computed(() => (snapshot.value?.graphs ?? []).map(g => {
  const checkouts = working.value.filter(t => t.anchor && t.graphRoot === g.gitRoot);
  const commits = withAmendments(g.commits, checkouts);
  const latest = working.value[0];
  const tip = latest?.graphRoot === g.gitRoot ? latest.head : undefined;
  return { ...g, checkouts, problems: graphChapters(commits, checkouts.map(t => t.anchor!), tip) };
}));
const sections = computed(() => {
  const [latest, ...others] = working.value;
  const { current, earlier } = checkoutHistory(graphs.value, latest);
  return [
    { trees: latest ? [latest] : [], repos: current },
    { trees: others.filter(t => !t.anchor), repos: earlier },
  ];
});

function tipCommit(tree: WorkingTree) {
  return graphs.value.find(g => g.gitRoot === tree.graphRoot)?.problems
    .flatMap(g => g.range).find(c => c.oid === tree.head);
}

const tipStatus = computed(() => {
  const tree = working.value[0];
  if (!tree?.head || tree.workspaceOnly || tree.rebased || tree.tipAncestor || tree.samePatch) return;
  const repo = graphs.value.find(g => g.gitRoot === tree.graphRoot);
  if (!repo?.target) return;
  const tip = tipCommit(tree);
  if (!tip) return "No link found to this chat’s commits";
  if (tip.main || tip.match === "ancestor") return `In ${repo.target} history`;
  if (tip.same) return `Same patch on ${repo.target}`;
  if (tip.match === "sourced") return `Credited by ${repo.target}`;
  if (tip.match === "absorbed") return `Edits included on ${repo.target}`;
  const source = repo.commits.find(c => c.oid === tip.parent && (c.match === "sourced" || c.same));
  if (source) {
    const count = (tip.skipped ?? 0) + 1;
    return `${count} local ${count === 1 ? "commit" : "commits"} since the version ${source.same ? "matched" : "used"} on ${repo.target}`;
  }
  if (tip.atRef) return `At ${tip.atRef} · unconfirmed on ${repo.target}`;
  return `No confirmed match on ${repo.target}`;
});

const failures = computed(() => snapshot.value?.checks?.filter(c => !c.passed && !c.note).length ?? 0);
const repeatedFailure = computed(() => {
  const checks = snapshot.value?.checks;
  return checks && failures.value > 1 && failures.value === checks.length && checks.every(c => c.name === checks[0].name) ? checks[0].name : undefined;
});
const latestChecks = computed(() => snapshot.value?.latestChecks?.filter(c => !c.earlier) ?? []);
const earlierBuilds = computed(() => snapshot.value?.latestChecks?.filter(c => c.earlier) ?? []);


function checkoutLabel(tree: WorkingTree) {
  if (tree.workspaceOnly) return "Working directory · " + tree.gitRoot.split("/").pop();
  return (tree.worktree ? "Worktree" : "Checkout") + " · " + tree.gitRoot.split("/").pop();
}

function openTip(tree: WorkingTree) {
  const subject = tree.subject || tipCommit(tree)?.subject;
  emit('open-diff', tree.gitRoot, [{ oid: tree.head, subject: subject || tree.head }], 0);
}

function reviewWorking(tree: WorkingTree) {
  emit("open-diff", tree.gitRoot, [{oid: "working", subject: "Uncommitted changes"}], 0);
}

// The viewer is keyed by conversation. Prefetch once, then refresh while visible.
let request: AbortController | undefined;
let pending = false;
async function loadGraph(mode: "prefetch" | "open" | "refresh") {
  if (props.suspended || !props.conversationId || document.hidden) return;
  const force = mode === "refresh";
  if (request && !force) { pending = true; return; }
  request?.abort();
  request = new AbortController();
  const { signal } = request;
  refreshing.value = force;
  try {
    const params = new URLSearchParams({ chat: props.conversationId });
    if (!force && snapshot.value?.version) params.set("version", snapshot.value.version);
    if (mode === "prefetch") params.set("prefetch", "1");
    const response = await fetch(`/api/chat-graph?${params}`, {
      method: force ? "POST" : "GET", signal, priority: mode === "prefetch" ? "low" : "auto",
    });
    if (!response.ok) throw new Error(`Failed to get chat graph (${response.status})`);
    const next = response.status === 204 ? snapshot.value : await response.json();
    if (!signal.aborted) {
      snapshot.value = next;
      error.value = "";
    }
  } catch (cause) {
    if (!signal.aborted) error.value = String(cause);
  } finally {
    if (!signal.aborted) {
      request = undefined;
      refreshing.value = false;
      if (pending && props.isOpen) void loadGraph("open");
      pending = false;
    }
  }
}
if (!props.isOpen) void loadGraph("prefetch");
onBeforeUnmount(() => request?.abort());
watch(() => props.isOpen && !props.suspended, (visible, _, cleanup) => {
  if (!visible) return;
  void nextTick(() => dialog.value?.focus({ preventScroll: true }));
  const refresh = () => void loadGraph("open");
  refresh();
  const events = new AbortController();
  const { signal } = events;
  window.addEventListener("focus", refresh, { signal });
  document.addEventListener("visibilitychange", refresh, { signal });
  window.addEventListener("shelley:chat-graph", event => {
    const changed = (event as CustomEvent<string | null>).detail;
    if (!changed || changed === props.conversationId) refresh();
  }, { signal });
  window.addEventListener("keydown", event => {
    if (event.key !== "Escape") return;
    event.stopPropagation();
    emit("close");
  }, { signal, capture: true });
  cleanup(() => events.abort());
}, { immediate: true });
</script>

<style>
.chat-graph {
  --saved:#905310; --green:#007962; --purple:#7650b9; --red:#b3382c; --blue:#2560a6;
  --say:color-mix(in srgb,#236fb5 11%,transparent);
  --mute:color-mix(in srgb,var(--text-primary) 28%,var(--text-secondary));
  --rule:color-mix(in srgb,currentColor 13%,transparent);
  width:min(100%,680px); max-height:94dvh; overflow:auto; overscroll-behavior:contain;
  background:var(--bg-base); color:var(--text-primary); border-radius:14px;
  padding:0 16px 16px; outline:none; font-size:14px; line-height:20px; box-sizing:border-box;
}
.dark .chat-graph { --saved:#ffca86; --green:#5cdabb; --purple:#c4a0ff; --red:#ff9c8f; --blue:#95c8ff; --say:color-mix(in srgb,#82bcfc 20%,transparent); }
.chat-graph button { background:none; border:0; color:inherit; font:inherit; text-align:left; padding:0; cursor:pointer; }
.chat-graph header { position:sticky; top:0; z-index:2; display:flex; flex-wrap:wrap; gap:6px; align-items:center; justify-content:space-between; padding:10px 0 8px; background:var(--bg-base); color:var(--mute); }
.chat-graph header > button { margin-right:-8px; padding:6px 8px; font-size:24px; line-height:1; }
.chat-graph .refresh-graph { display:grid; place-items:center; width:40px; height:40px; margin:0; font-size:16px; }
.chat-graph .refresh-graph:disabled { cursor:progress; }
.chat-graph .refresh-graph:hover { color:var(--text-primary); }
.chat-graph header .all-git { font-size:13px; color:var(--blue); margin:0; padding:10px 0; }
.chat-graph .all-git:hover { text-decoration:underline; }
.chat-graph summary { cursor:pointer; }
@media (max-width:480px) {
  .chat-graph .branch-heading span { display:none; }
}
.chat-graph h2,.chat-graph h3 { margin:0; font:inherit; font-weight:600; letter-spacing:0; }
.chat-graph h3 { padding:8px 0; }
.chat-graph p { margin:0; color:var(--mute); overflow-wrap:anywhere; }
.chat-graph .status { padding:10px 0; font-size:13px; }
.chat-graph code { background:none; padding:0; color:inherit; font:12px/20px ui-monospace,monospace; }

.chat-graph .say { display:block; width:fit-content; max-width:100%; box-sizing:border-box; margin-top:5px; padding:4px 10px; border-radius:11px 11px 11px 4px; background:var(--say); font-size:13px; line-height:18px; overflow-wrap:anywhere; }
.chat-graph h2.branch-heading { margin-right:auto; font-size:19px; color:var(--text-primary); letter-spacing:-.5px; }
.chat-graph .annotation-state { font-size:13px; padding:7px 0 12px; }
.chat-graph .investigation { padding:4px 0 14px; overflow-wrap:anywhere; }
.chat-graph .earlier,.chat-graph .investigation h3 { color:var(--mute); font-size:13px; }
.chat-graph .investigation summary { color:var(--blue); font-size:13px; padding:4px 0; }
.chat-graph .working-branches .comparison { font-size:13px; color:var(--text-primary); }
.chat-graph .working-branches h3.earlier { padding-bottom:0; }
.chat-graph .comparison span { display:inline-block; color:var(--mute); font-size:12px; }
.chat-graph .finding { display:block; width:100%; padding:7px 0; color:var(--mute); }
.chat-graph .finding:hover { text-decoration:underline; }
.chat-graph .check-summary { color:var(--mute); font-size:13px; padding:10px 0 14px; }
.chat-graph .check-summary .failed { color:var(--red); }
.chat-graph .other-checks { padding:6px 0 10px; }
.chat-graph .working-branches + .other-checks { margin:0; padding-top:0; }
.chat-graph .branch-checkout { font-size:12px; color:var(--mute); }
.chat-graph .branch-checkout button { display:flex; width:100%; justify-content:space-between; gap:10px; padding:4px 0; color:var(--blue); overflow-wrap:anywhere; }
.chat-graph .branch-checkout button code { flex:none; }
.chat-graph .branch-checkout button:hover { text-decoration:underline; }
.chat-graph .worktree-label { display:block; color:var(--mute); font-size:12px; }
.chat-graph .working-branches { border-top:1px solid var(--rule); color:var(--mute); font-size:12px; }
.working-branches article { padding:9px 0; overflow-wrap:anywhere; }
.working-branches .tip-subject { padding:0 0 2px; color:var(--text-primary); font-size:15px; order:-2; }
.working-branches .now { font-weight:600; color:var(--text-primary); margin-right:6px; }
.working-branches .state { display:flex; align-items:baseline; justify-content:space-between; flex-wrap:wrap; gap:0 10px; }
.working-branches .state .pending { padding:0; }
.working-branches .tip-status { color:var(--text-primary); font-size:13px; font-weight:550; margin-top:4px; display:block; }
.working-branches .standalone { display:flex; flex-direction:column; padding-left:20px; }
.standalone .state { order:-1; }
.standalone .state,.standalone .branch-tip { position:relative; }
.standalone .state::before,.standalone .branch-tip::before { content:""; position:absolute; left:-18px; top:5px; width:7px; height:7px; border:2px solid var(--purple); border-radius:50%; }
.standalone .state::after { content:""; position:absolute; left:-14px; top:14px; bottom:-6px; border-left:2px solid var(--purple); }
.standalone .branch-tip::before { background:var(--purple); }
.working-branches .branch-tip { display:grid; grid-template-columns:minmax(0,1fr) auto; align-items:baseline; column-gap:10px; }
.working-branches .branch-tip > :is(button,span) { grid-area:1/2; }
.working-branches strong { font-size:13px; color:var(--purple); font-weight:550; }
.working-branches .upstream strong { color:var(--green); }
.working-branches small { grid-column:1/-1; font:inherit; }
.working-branches button { color:var(--blue); padding:3px 0; margin-right:8px; }
.working-branches .branch-tip button { margin:0 0 0 auto; flex:none; }
.working-branches .checkout-note { padding-bottom:10px; }
.working-branches button:hover { text-decoration:underline; }
@media (max-width:560px) {
  .chat-graph { max-height:100dvh; height:100%; border-radius:0; padding-bottom:24px; }
}
</style>
