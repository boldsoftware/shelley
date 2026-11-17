import assert from "node:assert/strict";
import { JSDOM } from "jsdom";
import { pastedHtmlToText } from "./pasteHtml";

Object.assign(globalThis, { DOMParser: new JSDOM().window.DOMParser });

function check(name: string, html: string, want: string | null) {
  assert.equal(pastedHtmlToText(html), want, name);
}

check("no list leaves paste to the browser", "<p>Hello <b>world</b></p>", null);

check(
  "bullets and numbering",
  "<p>Plan:</p><ul><li>one</li><li>two</li></ul><ol><li>first</li><li>second</li></ol><p>Done.</p>",
  "Plan:\n\n- one\n- two\n1. first\n2. second\n\nDone.",
);

check(
  "ordered list honors start and value",
  '<ol start="3"><li>c</li><li value="7">g</li><li>h</li></ol>',
  "3. c\n7. g\n8. h",
);

check(
  "nested lists indent under the parent item's content",
  "<ol><li>top<ul><li>inner<ul><li>deep</li></ul></li></ul></li><li>next</li></ol>",
  "1. top\n   - inner\n     - deep\n2. next",
);

// Google Docs nests lists directly inside lists and wraps item text in <p>.
check(
  "google docs",
  '<meta charset="utf-8"><b style="font-weight:normal;" id="docs-internal-guid-1">' +
    '<ul style="margin-top:0"><li dir="ltr" aria-level="1"><p dir="ltr" role="presentation"><span>Alpha</span></p></li>' +
    '<ul><li aria-level="2"><p role="presentation"><span>Beta</span></p></li></ul>' +
    '<li aria-level="1"><p role="presentation"><span>Gamma</span></p></li></ul></b>',
  "- Alpha\n  - Beta\n- Gamma",
);

check(
  "whitespace collapses, line breaks and paragraphs inside items stay indented",
  "<ul>\n  <li>\n    multi\n    word <i>item</i>\n  </li>\n  <li><p>para one</p><p>para two<br>broken</p></li>\n</ul>",
  "- multi word item\n- para one\n  para two\n  broken",
);

check(
  "hidden content and styles are dropped",
  '<style>li{color:red}</style><ul><li>shown<span style="display: none">hidden</span></li></ul>',
  "- shown",
);

check(
  "preformatted text keeps its whitespace",
  "<ul><li>run:<pre>a  b\n  c</pre></li></ul>",
  "- run:\n  a  b\n    c",
);

check(
  "table cells are tab separated",
  "<table><tr><th>k</th><th>v</th></tr><tr><td>a</td><td>1</td></tr></table><ul><li>x</li></ul>",
  "k\tv\na\t1\n\n- x",
);
