import type { editor } from "monaco-editor";
import type { GitFileDiff } from "../../types";

export interface NewDraftDiffComment {
  root: string;
  machine: string;
  diff: string;
  to: string;
  path: string;
  side: "left" | "right";
  line: number | null;
  endLine: number | null;
  quote: string;
  context?: string;
  text: string;
}

export interface DraftDiffComment extends NewDraftDiffComment {
  // Offset into the composer.
  id: number;
  block: string;
}

export function draftCommentLocation(note: NewDraftDiffComment, display = true): string {
  const path =
    display && note.path.startsWith("commit-message:")
      ? `Commit ${note.path.slice("commit-message:".length, "commit-message:".length + 8)}`
      : note.path;
  if (note.line === null) return path;
  const lines = note.endLine === note.line ? note.line : `${note.line}–${note.endLine}`;
  return `${path}:${lines} (${note.side === "left" ? "old" : "new"})`;
}

const REVIEW_PREFIX = "> Diff comment: ";
export function hasDraftDiffComments(value: string): boolean {
  return value.includes(REVIEW_PREFIX);
}

export function formatDraftDiffComment(note: NewDraftDiffComment): string {
  const repo = note.machine ? `VM ${note.machine}:${note.root}` : note.root;
  const range =
    note.diff === "working" && note.to === "working"
      ? "working changes"
      : `${note.diff} → ${note.to}`;
  return [
    `${REVIEW_PREFIX}${repo} · ${range}`,
    `> ${draftCommentLocation(note, false)}${note.line === null ? " (file)" : ""}`,
    ...(note.quote ? quoteLines(note.quote, "> ") : []),
    ...(note.context ? [">", ...quoteLines(note.context, "> ")] : []),
    "",
    note.text,
    "",
    "",
    "",
  ].join("\n");
}

function quoteLines(text: string, prefix: string): string[] {
  return text
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .map((line) => `${prefix}${line}`);
}

export function draftDiffContext(
  file: GitFileDiff,
  changes: readonly editor.ILineChange[] | null | undefined,
  side: NewDraftDiffComment["side"],
  line: number,
  endLine: number,
): string | undefined {
  const ranges = (change: editor.ILineChange) => ({
    left: [change.originalStartLineNumber, change.originalEndLineNumber] as const,
    right: [change.modifiedStartLineNumber, change.modifiedEndLineNumber] as const,
  });
  const change = changes?.find((change) => {
    const [start, end] = ranges(change)[side];
    return start <= endLine && end >= line;
  });
  if (!change) return;
  const { left, right } = ranges(change);
  const offset = Math.max(0, line - (side === "left" ? left[0] : right[0]));
  function excerpt(label: string, source: string, [start, end]: readonly [number, number]) {
    if (!end) return `${label}: (no lines)`;
    const first = Math.max(start, Math.min(start + offset - 3, end - 7));
    const last = Math.min(end, first + 7);
    const lines = source
      .split("\n")
      .slice(first - 1, last)
      .map((text) => (text.length > 280 ? `${text.slice(0, 280)}…` : text));
    return [
      `${label} (${first === last ? `line ${first}` : `lines ${first}–${last}`}${first > start || last < end ? ", excerpt" : ""}):`,
      ...lines,
    ].join("\n");
  }
  return [
    "Change when commented:",
    excerpt("Before", file.oldContent, left),
    excerpt("After", file.newContent, right),
  ].join("\n");
}

export function readDraftDiffComments(value: string): DraftDiffComment[] {
  const notes: DraftDiffComment[] = [];
  for (const match of value.matchAll(
    /^> Diff comment: (.+) · (.+)\n> (.+)\n((?:> .*\n)*)(?:>\n((?:> .*\n)*))?\n/gm,
  )) {
    const [header, repo, range, location, quote, context] = match;
    const revision = range === "working changes" ? ["working", "working"] : range.split(" → ");
    const remote = /^VM ([^:]+):(.*)$/.exec(repo);
    const lines = /^(.+):(\d+)(?:–(\d+))? \((old|new)\)$/.exec(location);
    const path = lines?.[1] ?? (location.endsWith(" (file)") ? location.slice(0, -7) : "");
    // Plain prose stays editable. A gap separates it from text added later.
    const text = value
      .slice(match.index + header.length)
      .split(/\n{3,}|\n\n(?=> Diff comment: )/, 1)[0]
      .trimEnd();
    if (!path || !text.trim() || revision.length !== 2) continue;
    notes.push({
      id: match.index,
      block: header + text,
      root: remote?.[2] ?? repo,
      machine: remote?.[1] ?? "",
      diff: revision[0],
      to: revision[1],
      path,
      side: lines?.[4] === "old" ? "left" : "right",
      line: lines ? Number(lines[2]) : null,
      endLine: lines ? Number(lines[3] ?? lines[2]) : null,
      quote: quote.replace(/^> /gm, "").slice(0, -1),
      context: context?.replace(/^> /gm, "").slice(0, -1),
      text,
    });
  }
  return notes;
}

export function editDraftDiffComment(value: string, note: DraftDiffComment, text: string): string {
  const { id, block } = note;
  if (value.slice(id, id + block.length) !== block) return value;
  const updated = block.slice(0, block.length - note.text.length) + text;
  return value.slice(0, id) + updated + value.slice(id + block.length);
}

export function matchesDraftDiffLines(note: DraftDiffComment, source: string): boolean {
  if (note.line === null || note.endLine === null) return false;
  const code = source
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .slice(note.line - 1, note.endLine)
    .join("\n");
  return note.quote === code || note.quote.startsWith(`${code}\n★ `);
}

export function mountDraftDiffComments(
  codeEditor: editor.ICodeEditor,
  notes: readonly DraftDiffComment[],
  openEdit: (note: DraftDiffComment) => void,
): () => void {
  const model = codeEditor.getModel();
  if (!model || !notes.length) return () => {};
  const zones = new Map<Element, { id: string; zone: editor.IViewZone }>();
  const observer = new ResizeObserver((entries) => {
    if (codeEditor.getModel() !== model) return;
    codeEditor.changeViewZones((accessor) => {
      for (const { target } of entries) {
        const item = zones.get(target);
        if (!item) continue;
        const height = Math.ceil(target.getBoundingClientRect().height);
        if (height === item.zone.heightInPx) continue;
        item.zone.heightInPx = height;
        accessor.layoutZone(item.id);
      }
    });
  });
  codeEditor.changeViewZones((accessor) => {
    for (const note of notes) {
      if (note.endLine === null || note.endLine > model.getLineCount()) continue;
      const host = document.createElement("div");
      const stack = document.createElement("div");
      stack.className = "diff-draft-inline-stack";
      const card = document.createElement("div");
      card.className = "diff-draft-inline";
      const label = document.createElement("strong");
      label.textContent = "Draft comment";
      const body = document.createElement("div");
      body.textContent = note.text;
      const edit = document.createElement("button");
      edit.type = "button";
      edit.className = "btn-text";
      edit.textContent = "Edit";
      edit.setAttribute("aria-label", "Edit draft comment");
      edit.onclick = () => openEdit(note);
      card.onmousedown = (event) => event.stopPropagation();
      card.onclick = (event) => event.stopPropagation();
      card.append(label, body, edit);
      stack.append(card);
      host.append(stack);
      const zone = { afterLineNumber: note.endLine, domNode: host, heightInPx: 64 };
      zones.set(stack, { id: accessor.addZone(zone), zone });
      observer.observe(stack);
    }
  });
  return () => {
    observer.disconnect();
    if (codeEditor.getModel() !== model) return;
    codeEditor.changeViewZones((accessor) => {
      for (const { id } of zones.values()) accessor.removeZone(id);
    });
  };
}
