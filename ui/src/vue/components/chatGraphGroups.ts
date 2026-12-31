import { layoutLanes, type GraphCommit } from "./chatGraphLanes";

function append<T>(map: Map<string, T[]>, key: string, value: T) {
  const values = map.get(key) ?? [];
  values.push(value);
  map.set(key, values);
  return values;
}

// Reflog order is edit history, never ancestry. Only the latest edit shares the
// original's place in the graph, unless another Git edge needs both nodes.
export function withAmendments(
  commits: GraphCommit[],
  checkouts: { head: string; anchor?: string; amendments?: GraphCommit[] }[],
) {
  if (!checkouts.some((t) => t.amendments?.length)) return commits;
  const replays = new Map<string, string>();
  const updated = commits.flatMap((original) => {
    const checkout = checkouts.find((t) => t.anchor === original.oid);
    if (!checkout?.amendments?.length) return [original];
    const drafts = checkout.amendments;
    const onto = drafts.find((c) => c.rewrite?.onto)?.rewrite?.onto;
    const separate = !!(
      onto ||
      original.main ||
      original.match ||
      (original.rewrite && !original.rewrite.combined) ||
      original.merges?.length ||
      commits.some((c) => c.parent === original.oid || c.carries?.includes(original.oid))
    );
    const tip: GraphCommit = {
      ...drafts[0],
      // A rebase links revisions, but the original's base is no longer a parent.
      rewrite: onto ? { from: original.oid, onto } : undefined,
      carries: onto ? [original.oid] : separate ? undefined : original.carries,
      parent: onto ? undefined : original.parent,
      skipped: onto ? undefined : original.skipped,
      amendments: {
        atTip: checkout.head === drafts[0].oid,
        versions: separate ? drafts : [...drafts, original],
        original: separate ? undefined : original,
      },
    };
    // linkBranch verifies each replay by patch ID. An amend breaks that proof.
    if (
      original.same &&
      original.matchOid &&
      drafts.every((d, i) => d.rewrite?.onto && d.rewrite.from === (drafts[i + 1] ?? original).oid)
    ) {
      tip.same = true;
      tip.match = "equivalent";
      tip.matchOid = original.matchOid;
      replays.set(original.oid, tip.oid);
    }
    return separate ? [tip, original] : [tip];
  });
  if (!replays.size) return updated;
  return updated.map((c) =>
    c.main && c.carries
      ? {
          ...c,
          carries: c.carries.map((id) => (c.merges?.includes(id) ? id : (replays.get(id) ?? id))),
        }
      : c,
  );
}

function problems(
  work: GraphCommit[],
  before: Map<string, string>,
  shared: Set<string>,
  tip?: string,
) {
  const edits = new Map<string, string>();
  const groups = new Map<string, GraphCommit[]>();
  const owner = new Map<string, string>();
  for (const c of work) {
    const edit = !c.main && c.rewrite && !c.rewrite.onto && !c.rewrite.combined && c.rewrite.from;
    const sibling = edit && edits.get(edit);
    const key = c.main
      ? c.oid
      : owner.get(c.oid) ||
        owner.get(c.copyOf ?? c.supersededBy ?? "") ||
        sibling ||
        (c.oid !== tip && c.related && owner.get(c.related.id)) ||
        c.oid;
    if (edit) {
      if (sibling === key) {
        if (!c.match) before.set(c.oid, "Alternate revision");
        before.set(edit, "Shared draft");
        shared.add(edit);
      }
      edits.set(edit, key);
    }
    append(groups, key, c);
    owner.set(c.oid, key);
    for (const id of c.carries ?? []) owner.set(id, key);
    if (!c.main && c.parent && !owner.has(c.parent)) owner.set(c.parent, key);
  }
  return groups;
}

function request(c: GraphCommit) {
  const quote = (c.amendments?.original ?? c).quote;
  const text = quote?.text.replace(/\s*\[\/tmp\/shelley-uploads\/[^\]]+\]/g, "").trim();
  return quote && text ? { ...quote, text } : undefined;
}

// A subset of the landed edits isn't another route into main. Keep actual
// merges, rewrites and the current checkout in the primary graph.
function groupIncluded(slice: GraphCommit[], range: GraphCommit[], tip?: string) {
  const lead = slice[0];
  if (
    !lead.main ||
    lead.oid !== range[0].oid ||
    !range.some((c) => c.same && c.matchOid === lead.oid)
  )
    return;
  const included = new Set<string>();
  for (const c of range) {
    if (c.match !== "absorbed" || c.matchOid !== lead.oid || c.oid === tip) continue;
    if (!c.rewrite && !c.supersededBy && !c.carries?.length) included.add(c.oid);
  }
  if (!included.size) return;
  const work = new Set(range.map((c) => c.oid));
  const later = new Set(included);
  for (const c of slice) {
    const links = c === lead ? c.merges : c.carries;
    if (links?.some((id) => included.has(id))) return;
    if (c.parent && work.has(c.parent) && later.has(c.oid) !== included.has(c.parent)) return;
    if (later.has(c.oid) && c.parent) later.add(c.parent);
  }
  lead.carries = lead.carries?.filter((id) => !included.has(id));
  const order = (a: GraphCommit, b: GraphCommit) =>
    Number(later.has(a.oid)) - Number(later.has(b.oid));
  slice.sort(order);
  range.sort(order);
  return included;
}

export function graphChapters(commits: GraphCommit[], anchors: string[] = [], tip?: string) {
  const work = commits.filter((c) => !c.base);
  if (!work.length) return [];
  const byId = new Map(commits.map((c) => [c.oid, c]));
  const keep = new Set(anchors);
  const pinned = new Set(anchors);
  const picks = new Map<string, GraphCommit[]>();
  const children = new Set<string>();
  const before = new Map<string, string>();
  const rebasedDrafts = new Map<string, string>();
  for (const c of work) {
    if (c.parent) {
      if (children.has(c.parent)) keep.add(c.parent);
      children.add(c.parent);
    }
    if (c.stash) {
      keep.add(c.oid);
      pinned.add(c.oid);
    }
    if (c.copyOf) {
      keep.add(c.copyOf);
      if (byId.get(c.copyOf)?.actions?.some((a) => a.label === "Cherry-picked")) {
        append(picks, c.copyOf, c);
        pinned.add(c.oid);
        keep.add(c.oid);
      }
    }
    for (const id of c.carries ?? []) keep.add(id);
    for (const id of c.merges ?? []) pinned.add(id);
    if (
      c.related ||
      c.amendments ||
      c.main ||
      c.match ||
      c.carries?.length ||
      c.checks?.some((t) => !t.passed)
    )
      keep.add(c.oid);
    if (c.rebasedOnto) keep.add(c.oid);
    const source = c.amendments?.original ?? c;
    if (c.supersededBy && !before.has(c.oid)) before.set(c.oid, "Earlier revision");
    const r = source.rewrite;
    if (r && !r.onto && !r.combined && byId.get(r.from)?.rewrite?.onto)
      rebasedDrafts.set(source.oid, r.from);
    if (r)
      before.set(
        r.from,
        r.combined
          ? `Combined into ${source === c ? "↑" : "original"} ${source.oid.slice(0, 8)}`
          : r.onto
            ? "Before rebase"
            : "Before amend",
      );
  }
  const shared = new Set<string>();
  const groups = problems(work, before, shared, tip);
  // A landing can claim a parent of the current tip. Show both paths to
  // that commit, without joining siblings just because they share a base.
  if (tip && groups.has(tip) && !children.has(tip)) {
    const path = new Set([tip]);
    for (const c of work) {
      if (c.parent && path.has(c.oid)) path.add(c.parent);
    }
    const connected = [...groups].filter(([, group]) => group.some((c) => path.has(c.oid)));
    if (connected.length > 1) {
      const joined = new Set(connected.flatMap(([, group]) => group));
      const head = byId.get(tip)!;
      commits = [head, ...commits.filter((c) => c !== head)];
      for (const [id] of connected) groups.delete(id);
      groups.set(
        tip,
        commits.filter((c) => joined.has(c)),
      );
    }
  }
  return Array.from(groups, ([id, group]) => {
    const members = new Set(group.map((c) => c.oid));
    const hidden = new Map<string, string>();
    const range = group.filter((c) => {
      const next = c.copyOf ?? c.supersededBy;
      if (
        !next ||
        !members.has(next) ||
        (c.copyOf && c.branch) ||
        c.main ||
        c.amendments ||
        c.result ||
        c.related ||
        c.checks?.some((t) => !t.passed) ||
        pinned.has(c.oid) ||
        shared.has(c.oid) ||
        children.has(c.oid) ||
        c.merges?.length ||
        (c.rewrite?.onto && rebasedDrafts.get(next) !== c.oid) ||
        c.rebasedOnto
      )
        return true;
      const replacement = byId.get(next)!;
      if (c.same && !(replacement.same && replacement.matchOid === c.matchOid)) return true;
      hidden.set(c.oid, next);
      return false;
    });
    const lead = range[0];
    let goal = group
      .filter((c) => !lead.main || c.main || c.same || c.supersededBy)
      .map(request)
      .find(Boolean);
    const title = lead.subject;
    const ids = new Set(range.map((c) => c.oid));
    const parents = new Map<string, string>();
    for (const c of range) {
      if (!ids.has(c.oid)) continue;
      let parent = c.parent;
      if (work.length > 5 && range.length >= 3 && !c.main && !c.rewrite && !c.amendments) {
        while (parent && ids.has(parent) && !keep.has(parent)) {
          const p = byId.get(parent)!;
          if (
            !p.parent ||
            !ids.has(p.parent) ||
            p.result ||
            p.actions?.length ||
            (p.branch && p.branch !== c.branch)
          )
            break;
          hidden.set(parent, c.oid);
          ids.delete(parent);
          parent = p.parent;
        }
      }
      if (parent) parents.set(c.oid, parent);
    }
    // Keep old versions reachable even when Git no longer lists them on a branch.
    const history = new Map<string, GraphCommit[]>();
    for (const c of group) {
      let id = hidden.get(c.oid);
      if (!id) continue;
      for (let n = 0; hidden.has(id); n++) {
        if (n >= hidden.size) throw new Error("Cyclic commit revisions");
        id = hidden.get(id)!;
      }
      hidden.set(c.oid, id);
      append(history, id, c);
    }
    const context = new Set(parents.values());
    const inGraph = (oid: string) => ids.has(oid) || context.has(oid);
    // A draft can reach the landing through its replacement. Draw that route
    // once, keeping the direct patch evidence and every actual merge.
    const carries = (c: GraphCommit, oid: string) => {
      if (!ids.has(oid)) return false;
      if (!c.main || c.merges?.includes(oid)) return true;
      const next = byId.get(oid)?.supersededBy;
      return !(
        next &&
        ids.has(next) &&
        byId.get(next)?.rewrite?.from === oid &&
        c.carries?.includes(next)
      );
    };
    // Keep the fork back to a shared draft through a collapsed amendment.
    const sources = (c: GraphCommit) => {
      if (!shared.size) return c.carries?.filter((oid) => carries(c, oid));
      const links = new Set(c.carries);
      for (const edit of history.get(c.oid) ?? []) {
        if (edit.rewrite && shared.has(edit.rewrite.from)) links.add(edit.rewrite.from);
      }
      return [...links].filter((oid) => carries(c, oid));
    };
    const slice: GraphCommit[] = commits
      .filter((c) => inGraph(c.oid))
      .map((c) => ({
        ...c,
        parent: ids.has(c.oid)
          ? parents.get(c.oid)
          : c.parent && inGraph(c.parent)
            ? c.parent
            : undefined,
        skipped: c.parent && parents.has(c.oid) && parents.get(c.oid) !== c.parent ? 1 : c.skipped,
        carries: ids.has(c.oid) ? sources(c) : undefined,
      }));
    // Copies alone do not tell us which way a patch moved.
    const picked = new Map<string, NonNullable<GraphCommit["actions"]>[number]>();
    for (const c of slice) {
      const copies = picks.get(c.oid);
      if (copies?.length !== 1 || !ids.has(copies[0].oid)) continue;
      const action = c.actions?.find((a) => a.label === "Cherry-picked");
      if (!action) continue;
      picked.set(copies[0].oid, action);
      c.carries = [...new Set([...(c.carries ?? []), copies[0].oid])];
    }
    // A live rebase has its own parent. Start the old graph below that base.
    const onto = lead.amendments?.atTip && lead.rewrite?.onto;
    const newBase = onto && !inGraph(onto) ? onto : undefined;
    if (newBase) {
      slice[0].parent = newBase;
      slice[0].carries = undefined;
      slice.splice(1, 0, { oid: newBase, subject: "", added: 0, removed: 0, base: true });
    }
    const included = groupIncluded(slice, range, tip);
    const { rows, width } = layoutLanes(slice);
    const offset = rows.some((r) => r.lane === 0) ? 0 : 1;
    const span = width - 1 - offset;
    const pitch = Math.min(14, 56 / Math.max(1, span)) * (span === 1 ? 1 : 0.8);
    const seenRefs = new Set<string>();
    const subjects = new Set<string>();
    const rebases = new Set<string>();
    const start = included ? rows.findIndex((row) => included.has(row.id)) : -1;
    const points = rows.map((row, i) => {
      const c = row.id === newBase ? slice[1] : byId.get(row.id)!;
      const base = !ids.has(c.oid);
      const branch =
        !base && c.branch && (c.main || !seenRefs.has(c.branch)) ? c.branch : undefined;
      if (branch) seenRefs.add(branch);
      const duplicate =
        subjects.has(c.subject) && (c.matchOid || c.copyOf || c.rewrite?.onto || before.has(c.oid));
      const part = included?.has(c.oid);
      const mini = c !== lead && !c.main && (c.same || (duplicate && (!part || c.copyOf)));
      if (!base) subjects.add(c.subject);
      const source = c.amendments?.original ?? c;
      const actions = c.actions?.filter((a) => {
        if (a.label === "Cherry-picked" && picked.get(picks.get(c.oid)?.[0]?.oid ?? "") === a)
          return false;
        if (a.label !== "Rebased" || !a.toolUseId) return true;
        if (rebases.has(a.toolUseId)) return false;
        rebases.add(a.toolUseId);
        return true;
      });
      const quote =
        !base && c.copyOf
          ? (request(c) ?? history.get(c.oid)?.map(request).find(Boolean))
          : !base && (c.related || (goal && source.quote?.id === goal.id))
            ? request(c)
            : undefined;
      const checks =
        c === lead ||
        c.main ||
        c.amendments ||
        c.same ||
        c.copyOf ||
        (lead.amendments && lead.rewrite?.from === c.oid)
          ? source.checks
          : source.checks?.filter((t) => !t.passed);
      if (quote && goal?.id === quote.id) goal = undefined;
      return {
        ...row,
        part,
        divider: i + 1 === start,
        notes: [] as NonNullable<GraphCommit["related"]>[],
        beforeRebase: c !== lead && c.rebasedOnto !== lead.oid ? c.rebasedOnto : undefined,
        c,
        base,
        branch,
        mini: !!mini && !c.stash,
        picked: picked.get(c.oid),
        source,
        actions,
        before: newBase && lead.rewrite?.from === c.oid ? "Previous tip" : before.get(c.oid),
        quote,
        checks,
        historyKind: c.parent && hidden.get(c.parent) === c.oid ? "commit" : "revision",
        history: [...(c.amendments?.versions.slice(1) ?? []), ...(history.get(row.id) ?? [])],
        gap: c.parent && inGraph(c.parent) ? c.skipped : undefined,
      };
    });
    // Consecutive matches to one landing share a single expandable excerpt list.
    let notes: (typeof points)[number]["notes"] | undefined;
    for (const [i, point] of points.entries()) {
      const note = point.c.related;
      if (!note || point.base) {
        notes = undefined;
        continue;
      }
      if (notes?.[0]?.id !== note.id) {
        const prev = points[i - 1];
        notes = prev?.base ? prev.notes : point.notes;
      }
      if (!notes.some((n) => n.text === note.text)) notes.push(note);
    }
    return {
      id,
      lead,
      goal,
      title,
      points,
      newBase,
      pitch,
      offset,
      gutter: 20 + pitch * span + (span === 1 ? 13 : 0),
      range,
    };
  });
}

export function checkoutHistory<
  T extends { gitRoot: string; problems: ReturnType<typeof graphChapters> },
>(
  graphs: T[],
  latest:
    | {
        gitRoot: string;
        graphRoot?: string;
        head: string;
        anchor?: string;
        tipAncestor?: string;
        amendments?: GraphCommit[];
      }
    | undefined,
) {
  if (!latest) return { current: graphs, earlier: [] };
  const root = latest.graphRoot ?? latest.gitRoot;
  const graph = graphs.find((g) => g.gitRoot === root);
  if (!graph) return { current: graphs, earlier: [] };
  const others = graphs.filter((g) => g !== graph);
  const oid = latest.amendments?.[0]?.oid ?? latest.anchor ?? latest.head;
  const active =
    graph.problems.find((g) => g.range.some((c) => c.oid === oid)) ??
    graph.problems.find((g) => g.lead.oid === latest.tipAncestor);
  if (!active) return { current: [graph, ...others], earlier: [] };
  const rest = graph.problems.filter((g) => g !== active);
  return {
    current: [{ ...graph, problems: [active] }],
    earlier: rest.length ? [{ ...graph, problems: rest }, ...others] : others,
  };
}
