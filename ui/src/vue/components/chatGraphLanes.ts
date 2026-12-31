export type GraphSource = { id: string; toolUseId?: string };
export type GraphCheck = GraphSource & {
  name: string;
  passed: boolean;
  note?: string;
  earlier?: boolean;
};
export type GraphLabel = { oid: string; subject: string };
type Excerpt = { id: string; text: string };
/** Commits arrive children first; see graphDrawn in server/chat_graph_drawing.go. */
export type GraphCommit = GraphLabel & {
  branch?: string;
  actions?: (GraphSource & { label: string })[];
  detail?: string;
  related?: Excerpt;
  amendments?: { atTip: boolean; versions: GraphCommit[]; original?: GraphCommit };
  copyOf?: string;
  stash?: string;
  atRef?: string;
  supersededBy?: string;
  rebasedOnto?: string;
  rewrite?: { from: string; combined?: boolean; onto?: string; target?: boolean };
  statsUnavailable?: boolean;
  added: number;
  removed: number;
  main?: boolean;
  base?: boolean;
  same?: boolean;
  parent?: string;
  skipped?: number;
  carries?: string[];
  merges?: string[];
  quote?: Excerpt;
  shots?: string[];
  result?: Excerpt;
  chapter?: Excerpt;
  checks?: GraphCheck[];
  match?: "equivalent" | "sourced" | "absorbed" | "ancestor";
  matchOid?: string;
};
export type GraphLine = {
  kind: "pass" | "in" | "out" | "merge" | "fork" | "join";
  lane: number;
  /** The dot's lane, for lines that curve into or out of it. */
  dot?: number;
  dashed?: boolean;
  compressed?: boolean;
  main?: boolean;
};
type GraphRow = { id: string; lane: number; lines: GraphLine[] };
type Lane = { targets: Set<string>; style: Pick<GraphLine, "main" | "dashed" | "compressed"> };

/** Lane 0 is the target branch. Solid lines are ancestry, dashed ones carried work. */
export function layoutLanes(commits: GraphCommit[]): { rows: GraphRow[]; width: number } {
  const lanes: (Lane | undefined)[] = [];
  const rows: GraphRow[] = [];
  function freeLane(i = 1) {
    while (lanes[i]) i++;
    return i;
  }

  for (const commit of commits) {
    const incoming: number[] = [];
    const lines: GraphLine[] = [];
    lanes.forEach((lane, i) => {
      if (!lane) return;
      if (lane.targets.has(commit.oid)) incoming.push(i);
      else lines.push({ kind: "pass", lane: i, ...lane.style });
    });
    const own = commit.main
      ? 0
      : (incoming.find((i) => !lanes[i]!.style.dashed) ??
        incoming.find((i) => lanes[i]!.targets.size === 1) ??
        freeLane());
    for (const i of incoming) {
      const { targets, style } = lanes[i]!;
      targets.delete(commit.oid);
      if (targets.size) {
        // Keep the shared return line open until its last source.
        lines.push(
          { kind: "pass", lane: i, ...style },
          { kind: "join", lane: i, dot: own, ...style },
        );
      } else {
        lines.push({ kind: i === own ? "in" : "merge", lane: i, dot: own, ...style });
        lanes[i] = undefined;
      }
    }
    // Reserve this dot's lane while opening forks, even if it ends here.
    const main = !!commit.main;
    const compressed = !!commit.skipped;
    const targets = new Set<string>();
    lanes[own] = { targets, style: { main, compressed } };
    if (commit.parent) {
      targets.add(commit.parent);
      lines.push({ kind: "out", lane: own, main, compressed });
    }
    const fork = (targets: Set<string>, dashed: boolean) => {
      // Return arrows always point left into the destination.
      const lane = freeLane(dashed ? own + 1 : 1);
      lanes[lane] = { targets, style: { dashed, main } };
      lines.push({ kind: "fork", lane, dot: own, dashed, main });
    };
    const sources = new Set<string>();
    for (const target of commit.carries ?? []) {
      if (commit.merges?.includes(target)) fork(new Set([target]), false);
      else sources.add(target);
    }
    if (sources.size) fork(sources, true);
    if (!commit.parent) lanes[own] = undefined;
    rows.push({ id: commit.oid, lane: own, lines });
  }
  return { rows, width: Math.max(1, lanes.length) };
}
