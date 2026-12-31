import assert from "node:assert/strict";
import { checkoutHistory, graphChapters, withAmendments } from "./chatGraphGroups";
import type { GraphCommit } from "./chatGraphLanes";

function commit(oid: string, options: Partial<GraphCommit> = {}): GraphCommit {
  return { oid, subject: oid, added: 1, removed: 0, parent: "base", ...options };
}
const base = commit("base", { main: true, base: true, parent: undefined });
const checks = [
  { id: "build", name: "Build", passed: true },
  { id: "test", name: "Go tests", passed: false },
];
const quote = { id: "goal", text: "Stop the stutter" };
const ids = (group: ReturnType<typeof graphChapters>[number]) => group.points.map((p) => p.id);
const fork = { main: true, base: true };
const [landing, other] = graphChapters([
  commit("land", { main: true, parent: "fork", skipped: 2, carries: ["ready", "earlier"] }),
  commit("earlier", { match: "absorbed", matchOid: "land" }),
  commit("ready", { parent: "fork", same: true, match: "equivalent", matchOid: "land" }),
  commit("fork", fork),
  commit("other", { subject: "land" }),
  base,
]);
assert.deepEqual(ids(landing), ["land", "ready", "fork", "earlier", "base"]);
assert.equal(other.id, "other", "a subject alone cannot establish a landing");
assert.deepEqual(
  landing.range.map((c) => c.oid),
  ["land", "ready", "earlier"],
  "diff navigation skips bases",
);
assert.equal(landing.points[0].gap, 2);
assert(landing.points[2].divider && landing.points[3].part);
assert(!landing.points[3].lines.some((line) => line.dashed));
assert(landing.points[0].lines.some((l) => l.kind === "fork" && l.dashed));

const connected = graphChapters(
  [
    commit("land", { main: true, carries: ["source"], checks }),
    commit("tip", { parent: "source", branch: "deploy", skipped: 1 }),
    commit("source", { branch: "ready", match: "sourced", matchOid: "land" }),
    commit("other", { branch: "other" }),
    base,
  ],
  ["tip"],
  "tip",
);
const { current, earlier } = checkoutHistory([{ gitRoot: "/repo", problems: connected }], {
  gitRoot: "/repo",
  head: "tip",
});
const [linked] = current[0].problems;
assert.deepEqual(ids(linked), ["tip", "land", "source", "base"]);
assert.deepEqual(
  linked.range.map((c) => c.oid),
  ["tip", "land", "source"],
);
assert.equal(linked.points[0].gap, 1);
assert.equal(linked.points[1].checks, checks);
assert(linked.points[2].lines.some((l) => l.kind === "merge" && l.dashed));
assert.deepEqual(
  earlier[0].problems.map((g) => g.id),
  ["other"],
);

const matched = { branch: "topic", matchOid: "land", match: "absorbed" as const };
const drafts = [
  commit("land", { main: true, parent: "fork", carries: ["old", "local", "draft"] }),
  commit("old", { ...matched, supersededBy: "draft" }),
  commit("local", {
    ...matched,
    match: "sourced",
    parent: "fork",
    rebasedOnto: "land",
    same: true,
    rewrite: { from: "draft" },
    carries: ["draft"],
  }),
  commit("draft", { ...matched, parent: "fork", quote, supersededBy: "local" }),
  commit("fork", fork),
  base,
];
const [outcome] = graphChapters(drafts);
assert.deepEqual(ids(outcome), ["land", "local", "fork"]);
assert.deepEqual(outcome.range, [drafts[0], drafts[2]]);
assert.equal(outcome.goal?.id, quote.id);
assert.deepEqual(outcome.points[1].history, [drafts[1], drafts[3]]);
assert(outcome.points[0].lines.some((l) => l.kind === "fork" && l.dashed && l.main));
const replay = drafts.map((c) => ({ ...c }));
replay[3].rewrite = { from: "old", onto: "fork" };
replay[3].carries = ["old"];
replay.push(...replay.splice(1, 1));
const [amendedReplay] = graphChapters(replay);
assert.deepEqual(ids(amendedReplay), ["land", "local", "fork"]);
assert.deepEqual(
  amendedReplay.points[1].history.map((c) => c.oid),
  ["draft", "old"],
);
replay[2].checks = checks;
const [failedReplay] = graphChapters(replay);
assert(ids(failedReplay).includes("draft"));
assert.equal(failedReplay.points[1].history.length, 0);
assert(!failedReplay.points[1].lines.some((line) => line.kind === "join"));
drafts[1].supersededBy = undefined;
assert.deepEqual(ids(graphChapters(drafts)[0]), ["land", "local", "fork", "old", "base"]);

const local = [
  commit("new", { rewrite: { from: "old" }, carries: ["old"] }),
  commit("old", { supersededBy: "new", checks }),
  base,
];
assert.deepEqual(graphChapters(local)[0].points[1].checks, [checks[1]]);
local[1].checks = [checks[0]];
assert.deepEqual(ids(graphChapters(local)[0]), ["new", "base"]);

const [amends] = graphChapters([
  ...local.slice(0, 2),
  commit("first", { subject: "new", supersededBy: "old", checks }),
  base,
]);
const failed = amends.points.find((p) => p.id === "first")!;
assert(failed.mini);
assert.equal(failed.before, "Earlier revision");
assert.deepEqual(failed.checks, [checks[1]]);

const run = [
  commit("tip", { parent: "mid", quote }),
  commit("mid", { parent: "prior" }),
  commit("prior", { parent: "checkout", checks, quote: { id: "q", text: "Before" } }),
  commit("checkout"),
  commit("new", { parent: "fork", rewrite: { from: "old", onto: "fork" }, carries: ["old"] }),
  commit("fork", fork),
  commit("old", { checks }),
  base,
];
const compact = graphChapters(run, ["checkout"]);
const [work, rebased] = compact;
assert.deepEqual(ids(work), ["tip", "prior", "checkout", "base"]);
assert.deepEqual(work.points[0].history, [run[1]]);
assert.equal(work.points[0].historyKind, "commit");
const chain = Array.from({ length: 8 }, (_, i) =>
  commit(String(i), { parent: i < 7 ? String(i + 1) : undefined }),
);
const [line] = graphChapters(chain);
assert.deepEqual(ids(line), ["0", "7"]);
assert.deepEqual(line.points[0].history, chain.slice(1, -1));
assert(work.points[0].lines.some((l) => l.kind === "out" && l.compressed));
assert.equal(work.points[0].quote?.id, quote.id);
assert.equal(work.goal, undefined);
assert(!work.points[1].quote);
assert.deepEqual(work.points[1].checks, [checks[1]]);
assert.equal(rebased.points[2].before, "Before rebase");
assert(!rebased.lead.checks);
assert(rebased.points[0].lines.some((l) => l.kind === "fork" && l.dashed));
const original = commit("original", { checks, quote });
const tree = { anchor: original.oid, head: "tip", amendments: [commit("tip"), commit("draft")] };
const live = withAmendments([original, base], [tree]);
{
  const [group] = graphChapters(live);
  const [tip] = group.points;
  assert.deepEqual(ids(group), ["tip", "base"]);
  assert(tip.c.amendments?.atTip);
  assert.equal(tip.historyKind, "revision");
  assert.deepEqual(
    tip.history.map((c) => c.oid),
    ["draft", "original"],
  );
  assert.deepEqual(
    tip.c.amendments.versions.map((c) => c.oid),
    ["tip", "draft", "original"],
  );
  assert(!tip.c.checks && !tip.c.quote && tip.source === original);
  assert.deepEqual(tip.checks, checks);
  assert.equal(tip.quote?.id, quote.id);
}
const [edit] = withAmendments([original, base], [{ ...tree, head: "follow-up" }]);
assert.equal(edit.amendments?.atTip, false);
const replayed = commit("replayed", { rewrite: { from: "draft", onto: "newbase" } });
{
  const land = commit("land", { main: true, carries: [original.oid] });
  const tracked = [
    land,
    { ...original, same: true, match: "equivalent" as const, matchOid: land.oid },
    base,
  ];
  const tip = commit("tip", { rewrite: { from: original.oid, onto: base.oid } });
  const live = withAmendments(tracked, [{ ...tree, amendments: [tip] }]);
  const groups = graphChapters(live, [original.oid], tip.oid);
  assert.equal(groups.length, 1);
  assert.deepEqual(ids(groups[0]), ["land", "tip", "original", "base"]);
  assert.deepEqual(live[0].carries, ["tip"]);
  assert.equal(live[1].matchOid, "land");
  assert.equal(groups[0].points[2].before, "Before rebase");
  assert.deepEqual(land.carries, ["original"]);
  const edited = withAmendments(tracked, [{ ...tree, amendments: [commit("edit"), tip] }]);
  assert(!edited[1].matchOid);
  assert.deepEqual(edited[0].carries, ["original"]);
}
const afterRebase = withAmendments(
  [original, base],
  [{ ...tree, amendments: [commit("tip"), replayed, commit("draft")] }],
);
{
  const [current] = graphChapters(afterRebase);
  const [tip, parent, earlier] = current.points;
  assert.equal(tip.id, "tip");
  assert(!tip.c.parent && !tip.checks);
  assert.equal(tip.c.rewrite?.onto, "newbase");
  assert.equal(parent.id, "newbase");
  assert(parent.base && parent.lane === tip.lane);
  assert.deepEqual(
    tip.lines.map((l) => l.kind),
    ["out"],
  );
  assert.deepEqual(
    parent.lines.map((l) => l.kind),
    ["in"],
  );
  assert.deepEqual(
    tip.history.map((c) => c.oid),
    ["replayed", "draft"],
  );
  assert.equal(earlier.id, original.oid);
  assert.equal(earlier.before, "Previous tip");
  assert.equal(earlier.c.parent, base.oid);
  assert.equal(earlier.checks, checks);
}
const child = commit("child", { parent: original.oid });
const branched = withAmendments([child, original, base], [tree]);
assert(branched.includes(original) && branched[0].parent === original.oid);

const repo = { gitRoot: "/repo", problems: [other, landing, ...graphChapters(live)] };
const elsewhere = { gitRoot: "/elsewhere", problems: compact };
const repos = [elsewhere, repo];
const latest = { gitRoot: "/linked", graphRoot: repo.gitRoot, head: "ready" };
const focused = checkoutHistory(repos, latest);
assert.deepEqual(focused.current[0].problems, [landing]);
assert.deepEqual(
  focused.earlier[0].problems.map((g) => g.id),
  ["other", "tip"],
);
assert.equal(focused.earlier[1], elsewhere);
const amended = checkoutHistory(repos, { ...latest, ...tree, head: "follow-up" });
assert.equal(amended.current[0].problems[0].id, "tip");
assert.deepEqual(checkoutHistory(repos, { ...latest, head: "unknown" }).current, [repo, elsewhere]);
assert.deepEqual(checkoutHistory(repos, undefined).current, repos);

const followup = { ...latest, head: "unlinked-tip", tipAncestor: "land" };
assert.deepEqual(checkoutHistory(repos, followup).current[0].problems, [landing]);
assert(!landing.range.some((c) => c.oid === followup.head));
assert.deepEqual(checkoutHistory(repos, { ...followup, tipAncestor: "base" }).earlier, []);

const combined = commit("combined", {
  rewrite: { from: "fix", combined: true },
  carries: ["fix"],
  checks,
});
const [squash] = graphChapters(
  withAmendments([combined, commit("fix"), base], [{ ...tree, anchor: combined.oid }]),
);
assert.deepEqual(ids(squash), ["tip", "fix", "base"]);
assert.equal(squash.points[0].source, combined);
assert.equal(squash.points[1].before, "Combined into original combined");
assert(squash.points[0].lines.some((l) => l.kind === "fork" && l.dashed));

const copies = [commit("revision"), commit("copy", { copyOf: "revision" }), base];
assert.deepEqual(graphChapters(copies)[0].points[0].history, [copies[1]]);
copies[1].checks = checks;
assert.deepEqual(ids(graphChapters(copies)[0]), ["revision", "copy", "base"]);

const named = commit("named", { subject: "revision", branch: "fix", copyOf: "revision" });
const [shared] = graphChapters(
  [
    { ...copies[0], quote: { id: "first", text: "First" } },
    named,
    commit("draft", { supersededBy: "named", quote }),
    base,
  ],
  ["named"],
);
assert.equal(shared.points[1].quote?.id, quote.id);
assert.deepEqual(ids(shared), ["revision", "named", "base"]);
assert(shared.points[1].mini && shared.points[1].branch === "fix");

const rewrote = (from: string) => ({ rewrite: { from }, carries: [from] });
const [revisions] = graphChapters([
  commit("land", { main: true, carries: ["ready"], parent: "fork" }),
  commit("ready", { ...rewrote("mid"), match: "sourced", matchOid: "land", parent: "fork" }),
  commit("mid", { ...rewrote("draft"), supersededBy: "ready", parent: "fork" }),
  commit("alt", { ...rewrote("draft"), parent: "fork" }),
  commit("draft", { supersededBy: "alt", parent: "fork" }),
  commit("fork", { ...fork }),
  ...["one", "two", "three"].map((text) => commit(text, { related: { id: "land", text } })),
  base,
]);
assert.deepEqual(ids(revisions), [
  "land",
  "ready",
  "alt",
  "draft",
  "fork",
  "one",
  "two",
  "three",
  "base",
]);
assert.equal(revisions.points[2].before, "Alternate revision");
assert.equal(revisions.points[3].before, "Shared draft");
assert.equal(revisions.points[3].lines.filter((l) => l.dashed).length, 2);
assert.equal(revisions.points[4].notes.length, 3);
assert(!revisions.points.slice(5).some((p) => p.lines.some((l) => l.dashed) || p.notes.length));

const picked = commit("picked", {
  subject: "Chapters",
  actions: [{ id: "msg", label: "Cherry-picked" }],
});
const originalPatch = commit("first", { subject: "Chapters", copyOf: "picked", parent: "graph" });
const saved = commit("graph", { stash: "saved" });
const [chapter] = graphChapters([picked, originalPatch, saved, base], ["picked"], "picked");
assert.deepEqual(ids(chapter), ["picked", "first", "graph", "base"]);
assert.ok(chapter.points[0].lines.some((l) => l.kind === "fork" && l.dashed));
assert.ok(chapter.points[1].picked);
assert.equal(chapter.points[2].c.stash, "saved");
assert.equal(picked.carries, undefined);
const [unclear] = graphChapters([
  picked,
  originalPatch,
  commit("copy2", { copyOf: "picked" }),
  saved,
  base,
]);
assert.ok(!unclear.points.some((p) => p.picked));
