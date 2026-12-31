import { layoutLanes, type GraphCommit } from "./chatGraphLanes";

function equal(actual: unknown, expected: unknown, what: string) {
  const [a, e] = [JSON.stringify(actual), JSON.stringify(expected)];
  if (a !== e) throw new Error(`${what}: got ${a}, want ${e}`);
}
const commit = (oid: string, extra: Partial<GraphCommit> = {}): GraphCommit => ({
  oid,
  subject: oid,
  added: 1,
  removed: 0,
  ...extra,
});
const lines = (r: { lines: { kind: string; lane: number; dashed?: boolean }[] }) =>
  r.lines.map((l) => `${l.kind}${l.lane}${l.dashed ? "~" : ""}`).sort();

const { rows, width } = layoutLanes([
  commit("landed", {
    main: true,
    parent: "base",
    skipped: 2,
    carries: ["work"],
  }),
  commit("work", { parent: "base", carries: ["step"] }),
  commit("step", { parent: "base" }),
  commit("base", { main: true, base: true }),
]);
equal(
  rows.map((r) => r.id),
  ["landed", "work", "step", "base"],
  "order",
);
equal(
  rows.map((r) => r.lane),
  [0, 1, 2, 0],
  "lanes",
);
equal(lines(rows[0]), ["fork1~", "out0"], "landing carries the branch with a dashed line");
equal(lines(rows[1]), ["fork2~", "in1~", "out1", "pass0"], "ancestry continues solid");
equal(
  rows.map((row) => row.lines.filter((l) => l.compressed).map((l) => l.lane)),
  [[0], [0], [0], [0]],
  "only the skipped first-parent path is compressed, without extra rows",
);
equal(lines(rows[3]), ["in0", "merge1", "merge2"], "branches meet at their base");
equal(width, 3, "width");

const apart = layoutLanes([commit("a", { parent: "m" }), commit("m", { main: true }), commit("b")]);
equal(
  apart.rows.map((r) => r.lane),
  [1, 0, 1],
  "a finished lane is reused",
);
console.log("chatGraphLanes tests passed");
