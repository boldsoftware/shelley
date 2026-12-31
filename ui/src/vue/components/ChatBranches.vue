<template>
  <div ref="root" class="branches" :class="{ earlier }">
    <nav v-if="!earlier && groups.length > 3 && uniqueTitles" aria-label="Problems in this chat">
      <button v-for="g in groups" :key="g.lead.oid" type="button" @click="select(g.lead.oid, true)">
        <span>{{ g.title }}</span>
        <small :class="{ upstream: g.range.some(c => c.main) }">{{ location(g.range, g.lead) }} ↓</small>
      </button>
    </nav>
    <article v-for="g in groups" :key="g.id" :style="{ '--gutter': `${g.gutter}px` }">
      <div v-if="g.lead.rebasedOnto" class="divider rebase-divider">
        <span>↑ {{ g.lead.branch }}</span> rebased onto <code>{{ short(g.lead.rebasedOnto) }}</code>
      </div>
      <div v-for="p in g.points" :key="p.id" class="point" :data-oid="p.base ? undefined : p.id"
        :class="{ main: p.c.main, base: p.base, selected: !p.base && selected === p.id }">
        <span v-for="(line, i) in p.lines" :key="i" class="lane"
          :class="[line.kind, { dashed: line.dashed, compressed: line.compressed, main: line.main, left: line.dot !== undefined && line.lane < line.dot }]"
          :style="place(line, g.pitch, g.offset)" aria-hidden="true" />
        <span class="dot" aria-hidden="true" :style="{ left: `${6 + (p.lane - g.offset) * g.pitch}px` }" />
        <template v-if="p.base">
          <span class="base-label" :title="p.c.subject">{{ p.id === g.newBase ? 'Rebased onto' : 'Base' }} <span v-if="p.c.atRef" class="ref">{{ p.c.atRef }}</span> <code>{{ short(p.id) }}</code></span>
          <div v-if="p.id === g.newBase" class="divider history-divider">Before the rebase</div>
        </template>
        <template v-else>
          <div v-if="p.c.stash" class="stash"><i class="pi pi-inbox" aria-hidden="true" /> Stashed · <code>{{ short(p.c.stash) }}</code></div>
          <div class="heading">
            <button v-if="!p.mini" type="button" class="subject-button" :class="{ lead: p.c === g.lead }"
              :aria-expanded="expanded === p.id" @click="toggle(p.id)">
              {{ p.c.subject }}
            </button>
            <button type="button" class="hash" :aria-label="`Diff for ${short(p.id)}`" :title="p.c.subject"
              @click="select(p.id); emit('diff', g.range, g.range.indexOf(p.c))"><span v-if="p.c.amendments?.atTip || tip?.head === p.id">Tip </span><code>{{ short(p.id) }}</code></button>
          </div>
          <div class="meta">
            <span v-if="p.c.main || (p.branch && (p.id !== tip?.head || p.branch !== tip?.branch))" class="where">{{ p.c.main ? target : p.branch === 'main' ? 'Local main' : p.branch }}</span>
            <span v-if="p.beforeRebase" class="draft">Before rebase onto {{ short(p.beforeRebase) }}</span>
            <button v-if="p.before" type="button" class="draft" :aria-expanded="expanded === p.id" @click="toggle(p.id)">{{ p.before }}</button>
            <span v-if="!p.c.statsUnavailable && (p.c === g.lead || p.c.main)" class="size"><b>+{{ p.c.added }}</b> <i>−{{ p.c.removed }}</i></span>
            <button v-if="!p.part && p.c.match && p.c.matchOid && p.c.matchOid !== p.id" type="button" class="relation" :aria-expanded="expanded === p.id"
              @click="toggle(p.id)">{{ p.c.same && p.c.matchOid === g.lead.oid ? 'Same patch' : matchInfo(p.c, g.range)?.label + ' ' + short(p.c.matchOid) }}</button>
            <span v-if="p.c.atRef && !p.c.main && tip?.head !== p.id" class="where">On {{ p.c.atRef }}</span>
            <button v-if="p.picked" type="button" class="picked" @click="emit('jump',p.picked.id,p.picked)">Cherry-picked from</button>
            <button v-else-if="p.c.copyOf" type="button" class="draft" :aria-expanded="expanded === p.id" @click="toggle(p.id)">Same patch as {{ short(p.c.copyOf) }}</button>
            <button v-for="action in p.actions?.filter(a => a !== rewriteAction(p.c) && a.label !== 'Amended')" :key="`${action.id}:${action.toolUseId}:${action.label}`" type="button"
              class="action" @click="emit('jump', action.id, action)">{{ action.label }}&nbsp;↗</button>
          </div>
          <div v-if="p.c.rewrite?.onto && !p.c.rewrite.combined && !(g.newBase && p.c === g.lead)" class="rewrite">
            <button v-if="rewriteAction(p.c)" type="button" class="action" @click="jumpRewrite(p.c)">{{ rewriteLabel(p.c.rewrite) }}&nbsp;↗</button>
            <span v-else>{{ rewriteLabel(p.c.rewrite) }}</span>
          </div>
          <slot name="checkout" :oid="p.id" />
          <button v-if="p.quote" type="button" class="say" @click="emit('jump', p.quote.id)">“{{ p.quote.text }}”&nbsp;↗</button>
          <button v-if="p.source.result" class="finding" :title="p.source.result.text"
            @click="emit('jump', p.source.result.id)">{{ p.source.result.text }}&nbsp;↗</button>
          <GraphChecks v-if="p.checks?.length" :checks="p.checks" :label="p.c.amendments?.original ? 'Before original ' + short(p.source.oid) : 'Before commit'"
            @jump="emit('jump', $event.id, $event)" />
          <details v-if="p.history.length">
            <summary>{{ p.history.length }} earlier {{ p.historyKind }}{{ p.history.length === 1 ? '' : 's' }}</summary>
            <template v-for="(edit,i) in p.history" :key="edit.oid">
              <button type="button" class="edit" @click="select(p.id); emit('diff', p.history, i)">
                <span>{{ edit.subject }}</span><code>{{ short(edit.oid) }}</code>
              </button>
              <GraphChecks v-if="edit.checks?.length && edit !== p.source" :checks="edit.checks" :label="'Before ' + short(edit.oid)"
                @jump="emit('jump', $event.id, $event)" />
            </template>
          </details>
          <div v-if="expanded === p.id" class="evidence">
            <button type="button" @click="emit('diff', g.range, g.range.indexOf(p.c))">View diff · {{ short(p.id) }} ↗</button>
            <span v-if="!p.c.statsUnavailable && p.c !== g.lead && !p.c.main" class="size"><b>+{{ p.c.added }}</b> <i>−{{ p.c.removed }}</i></span>
            <p v-if="p.gap">{{ p.gap }} intervening {{ p.gap === 1 ? 'commit' : 'commits' }}</p>
            <GraphChecks v-if="p.source.checks?.length && p.source.checks.length !== p.checks?.length" :checks="p.source.checks"
              :label="'Before ' + short(p.source.oid)" @jump="emit('jump', $event.id, $event)" />
            <p v-if="p.c.stash">Stash <code>{{ short(p.c.stash) }}</code> has the same base and tracked files as this commit.</p>
            <p v-if="p.c.detail">{{ p.c.detail }}</p>
            <p v-if="p.c.match">{{ matchInfo(p.c, g.range)?.proof }}</p>
            <button v-if="p.source.chapter" type="button" @click="emit('jump',p.source.chapter.id)">Chapter · {{ p.source.chapter.text }} ↗</button>
            <div v-if="p.source.shots?.length" class="shots">
              <a v-for="path in p.source.shots" :key="path" :href="image(path)" target="_blank" rel="noopener"><img loading="lazy" :src="image(path)" alt="Screenshot from the chat" @error="hideBroken"></a>
            </div>
          </div>
        </template>
        <details v-if="p.notes.length" class="upstream-notes">
          <summary>Related work described in <code>{{ short(p.notes[0].id) }}</code></summary>
          <p v-for="note in p.notes" :key="note.text">“{{ note.text }}”</p>
        </details>
        <div v-if="p.divider" class="divider included">Included in this patch</div>
      </div>
      <button v-if="g.goal" type="button" class="say" @click="emit('jump', g.goal.id)">“{{ g.goal.text }}”&nbsp;↗</button>
    </article>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from "vue";
import type { graphChapters } from "./chatGraphGroups";
import GraphChecks from "./GraphChecks.vue";
import type { GraphCommit, GraphLabel, GraphLine, GraphSource } from "./chatGraphLanes";

const props = defineProps<{ tip?: { head: string; branch: string }; earlier: boolean; groups: ReturnType<typeof graphChapters>; target: string }>();
const emit = defineEmits<{ jump: [id: string, source?: GraphSource]; diff: [commits: GraphLabel[], index: number] }>();
const short = (oid?: string) => oid?.slice(0, 8);
const root = ref<HTMLElement>();
const expanded = ref("");

const selected = ref("");
const uniqueTitles = computed(() => new Set(props.groups.map(g => g.title)).size === props.groups.length);

function rewriteLabel(r: NonNullable<GraphCommit["rewrite"]>) {
  return r.onto ? `Rebased onto ${r.target ? props.target : short(r.onto)}` : "Amended";
}
function rewriteAction(c: GraphCommit) {
  return c.rewrite && c.actions?.find(a => a.label === (c.rewrite?.onto ? "Rebased" : "Amended"));
}
function jumpRewrite(c: GraphCommit) {
  const action = rewriteAction(c);
  if (action) emit("jump", action.id, action);
}
function location(range: GraphCommit[], lead: GraphCommit) {
  if (range.some(c => c.main)) return `On ${props.target.split("/").pop()}`;
  if (range.some(c => c.match === "absorbed")) return "Included";
  return lead.branch === "detached HEAD" ? "Detached" : lead.branch === "main" ? "Local main" : "Branch";
}

function select(id: string, jump = false) {
  selected.value = id;
  if (jump) root.value?.querySelector(`[data-oid="${id}"]`)?.scrollIntoView({ block: "start" });
}
function toggle(id: string) {
  select(id);
  expanded.value = expanded.value === id ? "" : id;
}
function matchInfo(c: GraphCommit, range: GraphCommit[]) {
  const ref = `${short(c.matchOid)} on ${props.target}`;
  switch (c.match) {
    case "equivalent": return { label: "Same patch as", proof: `The patch ID matches ${ref}.` };
    case "sourced": {
      if (c.same) return { label: "Same patch as", proof: `${ref} credits this commit and the patch IDs match.` };
      const landing = range.find(t => t.oid === c.matchOid);
      const revised = landing && !landing.statsUnavailable && !c.statsUnavailable &&
        (landing.added !== c.added || landing.removed !== c.removed);
      return { label: revised ? "Revised in" : "Source for", proof: `${ref} credits this commit as its source.` };
    }
    case "absorbed": return { label: "Included ↑", proof: `Matching additions and deletions were found together in ${ref}. Git ancestry is shown separately.` };
    case "ancestor": return { label: `In ${props.target} history ↑`, proof: `Git records this commit as an ancestor of ${props.target}.` };
  }
}
const image = (path: string) => `/api/read?path=${encodeURIComponent(path)}`;
function hideBroken(event: Event) {
  (event.target as HTMLElement).parentElement!.hidden = true;
}

function place(line: GraphLine, pitch: number, offset: number) {
  const other = line.dot ?? line.lane;
  return {
    left: `${5 + (Math.min(other, line.lane) - offset) * pitch}px`,
    width: `${2 + Math.abs(other - line.lane) * pitch}px`,
  };
}
</script>

<style scoped>
.branches { overflow-wrap:anywhere; }
.branches details { font-size:12.5px; color:var(--mute); margin-top:3px; overflow-wrap:anywhere; }
.branches summary { cursor:pointer; padding:2px 0; }
.branches .size { font-variant-numeric:tabular-nums; white-space:nowrap; }
.branches .size b { color:var(--green); font-weight:400; }
.branches .size i { color:var(--red); font-style:normal; }
.branches .finding { grid-column:1/-1; display:block; width:100%; padding:3px 0; color:var(--mute); font-size:13px; line-height:19px; overflow-wrap:anywhere; }
.branches .shots { display:flex; gap:8px; margin-top:8px; }
.branches .shots img { display:block; width:84px; height:112px; object-fit:cover; object-position:top; border:1px solid var(--rule); border-radius:6px; }
.branches nav { padding:4px 0 12px; }
.branches nav button { display:flex; width:100%; align-items:baseline; justify-content:space-between; gap:10px; padding:5px 2px; font-weight:550; line-height:19px; }
.branches nav span { min-width:0; overflow-wrap:anywhere; }
.branches nav small { white-space:nowrap; color:var(--purple); font-weight:500; }
.branches nav .upstream { color:var(--green); }
.branches article { border-top:1px solid var(--rule); padding:6px 0 12px; }
.branches article:has(> .divider) { border-top:0; padding-top:0; }
.divider { display:flex; align-items:center; flex-wrap:wrap; gap:5px; color:var(--mute); font-size:12px; line-height:18px; }
.history-divider { margin:14px 0 0 calc(-1 * var(--gutter)); font-weight:600; }
.included { flex-basis:100%; margin-top:14px; font-weight:600; }
.upstream-notes { color:var(--mute); font-size:12px; line-height:18px; }
.base > .upstream-notes { margin:14px 0 0 calc(14px - var(--gutter)); border-top:1px solid var(--rule); padding-top:10px; }
.upstream-notes summary { font-weight:600; }
.divider span { min-width:0; color:var(--purple); font-weight:550; }
.divider::after { content:""; flex:1; border-top:1px solid var(--rule); }
.branches .point { padding:10px 0 3px var(--gutter); position:relative; min-width:0; scroll-margin-top:100px; }
/* Each row draws its own slice of the lanes, so rows can grow without measuring. */
.lane { --tone:var(--purple); position:absolute; top:0; bottom:0; box-sizing:border-box; border:0 solid var(--tone); border-left-width:2px; }
.lane.main { --tone:var(--green); }
.lane.dashed { border-style:dashed; }
.lane.in { bottom:auto; height:var(--axis,20px); }
.lane.out { top:var(--axis,20px); }
.lane.merge { bottom:auto; height:calc(var(--axis,20px) + 1px); border-width:0 2px 2px 0; border-bottom-right-radius:12px; }
.lane.merge.left { border-width:0 0 2px 2px; border-radius:0 0 0 12px; }
.lane.fork { top:19px; border-width:2px 2px 0 0; border-top-right-radius:12px; }
.lane.fork.left { border-width:2px 0 0 2px; border-radius:12px 0 0 0; }
.lane.join { top:19px; bottom:auto; height:0; border-width:2px 0 0; }
.lane.fork.dashed::before { content:""; position:absolute; left:6px; top:-4.5px; box-sizing:border-box; width:7px; height:7px; border:solid var(--tone); border-width:2px 0 0 2px; transform:rotate(-28deg); }
.dot { position:absolute; z-index:1; top:15px; width:10px; height:10px; margin-left:-5px; box-sizing:border-box; border-radius:50%; background:var(--purple); }
.main > .dot { background:var(--green); }
.base > .dot { top:calc(var(--axis,20px) - 4px); width:8px; height:8px; margin-left:-4px; background:var(--bg-base); border:2px solid var(--mute); }
.point .lane.compressed { border-style:dotted; }
.point.selected > .dot { outline:2px solid var(--blue); outline-offset:2px; }
.point.selected .subject-button { color:var(--blue); }
.branches .subject-button { order:-2; flex-basis:100%; line-height:21px; margin-bottom:2px; letter-spacing:-.15px; min-width:0; overflow-wrap:anywhere; }
.branches .subject-button.lead { font-size:16px; font-weight:650; letter-spacing:-.3px; }
.branches .stash { flex-basis:100%; order:-3; color:var(--saved); font-size:13px; font-weight:550; margin-bottom:2px; }
.branches .picked { order:-1; color:var(--text-primary); font-size:13px; font-weight:550; }
.branches .base-label .ref { color:var(--green); }
.branches .hash { flex:none; color:var(--blue); background:none; padding:0; }
.branches .hash > span { font-size:12px; color:var(--mute); }
.meta,.base-label { display:flex; flex-wrap:wrap; align-items:baseline; gap:0 10px; color:var(--mute); font-size:12px; }
.branches .meta .where { color:var(--purple); font-weight:570; }
.branches .main .meta .where { color:var(--green); }
.branches .relation { color:var(--green); }
.branches .rewrite { grid-column:1/-1; font-size:12px; line-height:18px; color:var(--mute); margin:3px 0; }
.branches .say { border-radius:2px 9px 9px 2px; border-left:2px solid var(--blue); }
.evidence { margin-top:6px; padding:6px 10px; border-left:2px solid var(--rule); font-size:13px; }
.evidence button,details button { display:block; width:100%; padding:3px 0; overflow-wrap:anywhere; }
.evidence button { color:var(--blue); }
.branches button:hover { text-decoration:underline; text-underline-offset:3px; }

.branches details .edit { display:flex; align-items:baseline; gap:10px; padding:5px 0; }
.edit span { flex:1; }
.edit code { color:var(--blue); }

.branches .point .lane.compressed { border-style:solid; }
.branches .point .lane.out.compressed { mask:linear-gradient(black,black) top / 100% calc(100% - 14px) no-repeat,repeating-linear-gradient(black 0 2px,transparent 2px 5px) bottom / 100% 14px no-repeat; }
.branches .point.base { padding-block:0; --axis:9px; }
.branches .base-label,.branches .base-label code { font:11px/18px ui-monospace,monospace; }
.branches .base-label { gap:5px; width:fit-content; }
.branches .subject-button:not(.lead) { font-size:13.5px; font-weight:560; }
.branches .subject-button,.branches .say,.branches .finding { text-wrap:pretty; }
.branches > article > .say { margin-left:24px; }
.branches .say { font-size:13px; line-height:18px; display:block; margin-top:6px; margin-bottom:2px; padding:4px 8px; }

.branches .action,.branches .revisions { color:var(--blue); font-size:12px; overflow-wrap:anywhere; }
.branches .point:not(.base) { display:flex; flex-wrap:wrap; align-items:baseline; column-gap:9px; }
.branches .heading,.branches .meta { display:contents; }
.branches .where,.branches .draft,.branches .size { order:-1; }
.branches .hash code { font-size:12.5px; }
.branches .meta { font-size:13px; line-height:19px; }
.branches details,.branches .rewrite,.branches .graph-checks,.branches .evidence,.branches :slotted(.branch-checkout) { flex-basis:100%; min-width:0; }
.branches.earlier article { padding:2px 0 8px; }
</style>
