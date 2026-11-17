// Plain-text rendering of pasted HTML that keeps list structure as Markdown
// ("- " bullets, "1. " numbering), which a plain textarea paste would drop.

const SKIP = new Set(["HEAD", "TITLE", "META", "LINK", "STYLE", "SCRIPT", "TEMPLATE", "NOSCRIPT"]);
const PARAGRAPH = new Set(["P", "H1", "H2", "H3", "H4", "H5", "H6", "BLOCKQUOTE", "PRE", "TABLE"]);
const BLOCK = new Set([
  ...PARAGRAPH,
  "DIV",
  "SECTION",
  "ARTICLE",
  "HEADER",
  "FOOTER",
  "MAIN",
  "NAV",
  "ASIDE",
  "FIGURE",
  "FIGCAPTION",
  "ADDRESS",
  "DL",
  "DT",
  "DD",
  "HR",
  "TR",
  "CAPTION",
]);

interface Ctx {
  indent: string; // prefix for continuation lines
  inList: boolean;
  pre: boolean;
}

class Out {
  private text = "";
  private breaks = 0;
  private marker: string | null = null;
  private atLineStart = true;

  lineBreak(n: number) {
    if (this.text) this.breaks = Math.max(this.breaks, n);
  }

  hardBreak() {
    this.text += "\n".repeat(this.breaks + 1);
    this.breaks = 0;
    this.atLineStart = true;
  }

  setMarker(marker: string) {
    this.lineBreak(1);
    this.marker = marker;
  }

  write(s: string, ctx: Ctx) {
    if (!s) return;
    if (this.breaks) {
      this.text += "\n".repeat(this.breaks);
      this.breaks = 0;
      this.atLineStart = true;
    }
    if (this.atLineStart) {
      this.text += this.marker ?? ctx.indent;
      this.marker = null;
      this.atLineStart = false;
    }
    this.text += s;
  }

  endsWithSpace() {
    return this.atLineStart || this.breaks > 0 || /[ \t]$/.test(this.text);
  }

  toString() {
    return this.text.replace(/[ \t]+$/gm, "");
  }
}

/** Returns the Markdown-ish text for pasted HTML, or null when it has no lists. */
export function pastedHtmlToText(html: string): string | null {
  const body = new DOMParser().parseFromString(html, "text/html").body;
  if (!body.querySelector("li")) return null;
  const out = new Out();
  walkChildren(body, out, { indent: "", inList: false, pre: false });
  return out.toString();
}

function walkChildren(el: Element, out: Out, ctx: Ctx) {
  for (const child of el.childNodes) walk(child, out, ctx);
}

function walk(node: Node, out: Out, ctx: Ctx) {
  if (node.nodeType === 3) {
    writeText(node.nodeValue ?? "", out, ctx);
    return;
  }
  if (node.nodeType !== 1) return;
  const el = node as HTMLElement;
  const tag = el.tagName;
  if (SKIP.has(tag) || el.style?.display === "none") return;
  if (tag === "BR") return out.hardBreak();
  if (tag === "UL" || tag === "OL") return walkList(el, out, ctx);
  if ((tag === "TD" || tag === "TH") && el.previousElementSibling) out.write("\t", ctx);
  if (!BLOCK.has(tag)) return walkChildren(el, out, ctx);
  const n = PARAGRAPH.has(tag) && !ctx.inList ? 2 : 1;
  out.lineBreak(n);
  walkChildren(el, out, tag === "PRE" ? { ...ctx, pre: true } : ctx);
  out.lineBreak(n);
}

function writeText(s: string, out: Out, ctx: Ctx) {
  if (ctx.pre) {
    s.split("\n").forEach((line, i) => {
      if (i > 0) out.hardBreak();
      out.write(line, ctx);
    });
    return;
  }
  s = s.replace(/[ \t\n\r\f]+/g, " ");
  if (out.endsWithSpace()) s = s.replace(/^ /, "");
  out.write(s, ctx);
}

function walkList(list: Element, out: Out, ctx: Ctx) {
  out.lineBreak(1);
  const ordered = list.tagName === "OL";
  let n = Number(list.getAttribute("start") ?? 1);
  // Lists nested directly in a list (as Google Docs emits) belong to the item before them.
  let itemIndent = ctx.indent + "  ";
  for (const child of list.children) {
    if (child.tagName === "LI") {
      const value = child.getAttribute("value");
      if (value !== null) n = Number(value);
      const marker = ordered ? `${n++}. ` : "- ";
      itemIndent = ctx.indent + " ".repeat(marker.length);
      out.setMarker(ctx.indent + marker);
      walkChildren(child, out, { indent: itemIndent, inList: true, pre: false });
      out.lineBreak(1);
    } else {
      walk(child, out, { ...ctx, indent: itemIndent, inList: true });
    }
  }
  out.lineBreak(1);
}
