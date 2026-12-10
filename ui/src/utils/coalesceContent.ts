// Coalesce adjacent assistant text blocks before interpreting Markdown: a provider
// citation is block-relative, but the surrounding link or fence need not be.
import { Marked, type Token } from "marked";
import { createMathExtension } from "./markdownMath";
import { mayHoldSecretMarker } from "./secretMarkers";
import type { LLMContent } from "../types";

export interface Citation {
  // Message-global, 1-based citation number. The same number is used by the
  // inline <sup> marker and by the Sources list entry, so they always agree
  // even across multiple text runs in one message.
  num: number;
  url: string;
  title: string;
  citedText: string;
}

// A coalesced item is either a merged run of adjacent text blocks or a single
// passthrough non-text block (tool calls, thinking, web-search widgets, …).
export interface CoalescedItem {
  kind: "text" | "other";
  // For "text": the raw concatenation of the run (used by raw / markdown-off
  // mode, rendered through InlineText).
  text: string;
  // For "text": the run with linked passages and/or numbered source markers.
  markdownText: string;
  // Only numbered citations get a Sources entry, in the run first numbered.
  citations: Citation[];
  // Provider-supplied Search Suggestions HTML, kept in order across blocks.
  googleSearchSuggestions: string[];
  // For "other": the original block to dispatch on.
  content?: LLMContent;
}

export interface ContentEntity {
  key: string;
  kind: "thinking" | "content";
  items: CoalescedItem[];
  copyText: string;
}

function entityText(item: CoalescedItem): string {
  if (item.kind === "text") return item.text;
  return item.content?.Thinking || item.content?.Text || "";
}

// Split one rendered message into independently actionable content regions
// without changing the message's outer DOM identity. Each thinking block stands
// alone; adjacent non-thinking content remains grouped.
export function splitContentEntities(items: CoalescedItem[]): ContentEntity[] {
  const entities: ContentEntity[] = [];
  for (const item of items) {
    const kind = item.kind === "other" && item.content?.Type === 3 ? "thinking" : "content";
    const last = entities.at(-1);
    if (kind === "content" && last?.kind === "content") {
      last.items.push(item);
    } else {
      entities.push({ key: `${kind}-${entities.length}`, kind, items: [item], copyText: "" });
    }
  }
  for (const entity of entities) {
    entity.copyText = entity.items.map(entityText).filter(Boolean).join("\n");
  }
  return entities;
}

// The three providers describe positions in different units.
interface RawCitation {
  type?: string;
  url?: string;
  title?: string;
  cited_text?: string;
  start_index?: number;
  end_index?: number;
  end_utf16?: number;
}

interface LocatedCitation {
  source: RawCitation & { url: string };
  start?: number;
  end: number;
}

function locateCitations(text: string, raw: unknown, offset: number): LocatedCitation[] {
  let offsets: number[] | undefined;
  return parseCitations(raw).flatMap((rc) => {
    if (typeof rc.url !== "string" || !URL.canParse(rc.url) || !/^https?:\/\//i.test(rc.url))
      return [];
    let start: number | undefined;
    let end = text.length;
    if (rc.type === "web_search_result_location") start = 0;
    if (rc.type === "google_grounding") {
      const n = rc.end_utf16;
      if (
        n !== undefined &&
        Number.isInteger(n) &&
        n > 0 &&
        n <= text.length &&
        !(text.charCodeAt(n) >= 0xdc00 && text.charCodeAt(n) <= 0xdfff)
      ) {
        end = n;
        if (
          typeof rc.cited_text === "string" &&
          rc.cited_text &&
          text.slice(0, end).endsWith(rc.cited_text)
        ) {
          start = end - rc.cited_text.length;
        }
      }
    }
    if (rc.type === "url_citation") {
      const { start_index: a, end_index: b } = rc;
      if (
        a !== undefined &&
        b !== undefined &&
        Number.isInteger(a) &&
        Number.isInteger(b) &&
        a >= 0 &&
        b > a
      ) {
        // OpenAI counts Unicode code points; JS slices count UTF-16 code units.
        if (!offsets) {
          offsets = [0];
          for (const char of text) offsets.push(offsets[offsets.length - 1] + char.length);
        }
        if (b < offsets.length) [start, end] = [offsets[a], offsets[b]];
      }
    }
    return [
      {
        source: { ...rc, url: rc.url },
        start: start === undefined ? undefined : offset + start,
        end: offset + end,
      },
    ];
  });
}

function parseCitations(raw: unknown): RawCitation[] {
  if (!raw) return [];
  let arr: unknown = raw;
  if (typeof raw === "string") {
    const s = raw.trim();
    if (s === "" || s === "null") return [];
    try {
      arr = JSON.parse(s);
    } catch {
      return [];
    }
  }
  if (!Array.isArray(arr)) return [];
  return arr.filter((c): c is RawCitation => !!c && typeof c === "object");
}

// Escape a string for safe inclusion in an HTML attribute. The result is still
// run through DOMPurify downstream; this just prevents attribute breakout in
// the marker we synthesize.
function escapeAttr(s: string): string {
  return s
    .replace(/&/g, "&amp;")
    .replace(/"/g, "&quot;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

// Build the inline marker HTML for a set of citations, e.g.
//   <sup class="citation-refs"><a class="citation-ref" href=… >1</a>…</sup>
function markerHTML(refs: Citation[]): string {
  if (refs.length === 0) return "";
  const links = refs
    .map((cit) => {
      const title = escapeAttr(cit.title || cit.url);
      const href = escapeAttr(cit.url);
      return `<a class="citation-ref" href="${href}" title="${title}" target="_blank" rel="noopener noreferrer">${cit.num}</a>`;
    })
    .join("");
  return `<sup class="citation-refs">${links}</sup>`;
}

const markdown = new Marked({ breaks: true }).use(createMathExtension());

// Only edit inline tokens whose raw source can be located exactly. Marked strips
// prefixes from e.g. multiline list items; don't guess offsets when they differ.
function inlineRegions(text: string) {
  const regions: { start: number; end: number; token: Token }[] = [];
  const blocks = markdown.lexer(text);
  function walk(raw: string, offset: number, tokens: Token[], inline: boolean) {
    if (inline && tokens.some((token) => token.type === "html")) return;
    const content = tokens.map((token) => token.raw).join("");
    const i = raw.indexOf(content);
    if (i < 0 || i !== raw.lastIndexOf(content)) return;
    let start = offset + i;
    for (const token of tokens) {
      const end = start + token.raw.length;
      if (inline) regions.push({ start, end, token });
      else if (token.type === "list") walk(token.raw, start, token.items, false);
      else if ((token.type === "list_item" || token.type === "blockquote") && token.tokens)
        walk(token.raw, start, token.tokens, false);
      else if (
        (token.type === "text" || token.type === "paragraph" || token.type === "heading") &&
        token.tokens
      ) {
        walk(token.raw, start, token.tokens, true);
      }
      start = end;
    }
  }
  walk(text, 0, blocks, false);
  return regions;
}

function renderCitations(
  text: string,
  cites: LocatedCitation[],
  numbered: Map<string, Citation>,
  sources: Citation[],
) {
  if (!cites.length) return text;
  const regions = inlineRegions(text);
  const groups = new Map<number, LocatedCitation[]>();
  for (const cite of cites.sort((a, b) => a.end - b.end)) {
    const group = groups.get(cite.end) ?? [];
    group.push(cite);
    groups.set(cite.end, group);
  }
  let cursor = 0;
  const parts: string[] = [];
  const deferred: Citation[] = [];
  for (const [end, group] of groups) {
    const atEnd = regions.find((r) => r.start < end && end <= r.end);
    const plain =
      atEnd?.token.type === "text" &&
      !mayHoldSecretMarker(atEnd.token.raw) &&
      !/[`*_~[\]<>\\$|&]/.test(atEnd.token.raw);
    const refs: Citation[] = [];
    let from = end;
    let replacement = "";
    for (const { source, start } of group) {
      const { url } = source;
      const label = start === undefined ? "" : text.slice(start, end);
      const parenthesized = label.startsWith("(") && label.endsWith(")");
      const link =
        start !== undefined &&
        regions.find(
          (r) =>
            r.token.type === "link" &&
            r.token.href === url &&
            r.start === start + Number(parenthesized) &&
            r.end === end - Number(parenthesized),
        );
      if (start !== undefined && link && link.token.type === "link") {
        const collapse =
          parenthesized &&
          source.type === "url_citation" &&
          group.length === 1 &&
          start >= cursor &&
          link.token.text.replace(/^www\./i, "").toLowerCase() ===
            new URL(url).hostname.replace(/^www\./, "");
        if (!collapse) continue;
        from = start;
        // Keep structural whitespace (e.g. the space in "- ([host](url))").
        const before = regions.find((r) => r.token.type === "text" && r.end === start + 1);
        while (before && from > Math.max(cursor, before.start) && /[ \t]/.test(text[from - 1]))
          from--;
      } else if (
        group.length === 1 &&
        start !== undefined &&
        start >= cursor &&
        label.trim() &&
        label.length <= 40 &&
        !/[\r\n]/.test(label) &&
        plain &&
        atEnd.start <= start
      ) {
        from = start;
        replacement = `<a href="${escapeAttr(url)}" target="_blank" rel="noopener noreferrer">${escapeAttr(label)}</a>`;
        continue;
      }
      let ref = numbered.get(url);
      if (!ref) {
        ref = {
          num: numbered.size + 1,
          url,
          title: (typeof source.title === "string" && source.title) || url,
          citedText: typeof source.cited_text === "string" ? source.cited_text : "",
        };
        numbered.set(url, ref);
        sources.push(ref);
      }
      if (!refs.includes(ref)) refs.push(ref);
    }
    if (!replacement && !refs.length) continue;
    // Never splice a fallback marker into a link destination, code, or other syntax.
    const safeTextPoint =
      atEnd?.token.type === "text" &&
      !mayHoldSecretMarker(atEnd.token.raw) &&
      !/(?:\\|&[#\w]*)$/.test(text.slice(atEnd.start, end));
    if (refs.length && from === end && !safeTextPoint && atEnd?.end !== end) {
      for (const ref of refs) if (!deferred.includes(ref)) deferred.push(ref);
      continue;
    }
    parts.push(text.slice(cursor, from), replacement || markerHTML(refs));
    cursor = end;
  }
  parts.push(text.slice(cursor));
  if (deferred.length) {
    // An unfinished fence/HTML block can absorb even a separate final paragraph.
    const tail = "shelley-citation-boundary";
    if (markdown.lexer(text + "\n\n" + tail).at(-1)?.raw === tail)
      parts.push("\n\n", markerHTML(deferred));
    else parts.unshift(markerHTML(deferred), "\n\n");
  }
  return parts.join("");
}

export function coalesceContent(blocks: LLMContent[]): CoalescedItem[] {
  const items: CoalescedItem[] = [];
  const numbered = new Map<string, Citation>();
  let run: LLMContent[] = [];
  const flush = () => {
    if (!run.length) return;
    let text = "";
    const cites: LocatedCitation[] = [];
    const googleSearchSuggestions: string[] = [];
    for (const block of run) {
      const value = block.Text || "";
      cites.push(...locateCitations(value, block.Citations, text.length));
      text += value;
      if (block.GoogleSearchSuggestions)
        googleSearchSuggestions.push(block.GoogleSearchSuggestions);
    }
    const citations: Citation[] = [];
    const markdownText = renderCitations(text, cites, numbered, citations);
    items.push({ kind: "text", text, markdownText, citations, googleSearchSuggestions });
    run = [];
  };
  for (const block of blocks) {
    if (block.Type === 2) run.push(block);
    else {
      flush();
      items.push({
        kind: "other",
        text: "",
        markdownText: "",
        citations: [],
        googleSearchSuggestions: [],
        content: block,
      });
    }
  }
  flush();
  return items;
}
