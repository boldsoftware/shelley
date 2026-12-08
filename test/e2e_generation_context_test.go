package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// Ported from ui/e2e/generation-context.spec.ts.

// generationContextPage helps the descriptions pick the context card's
// rows the way the spec did: the model bar, and the button whose
// accessible name has "System Prompt:" (its text; the icon is
// aria-hidden). The button's innerText stands in for the accessible name
// the spec matched: it holds the screen-reader "Expand" or "Collapse" as a
// line of its own, where textContent runs it into the counts.
const generationContextPage = `window.__card = () => document.querySelector('[data-testid="generation-context"]');
window.__promptButton = () => {
  const card = window.__card();
  return card ? [...card.querySelectorAll('button')].find((b) => /System Prompt:/.test(b.textContent)) || null : null;
};
window.__promptRow = () => window.__promptButton()?.querySelector('[data-testid="system-prompt-metadata"]');
window.__promptText = () => window.__promptButton().innerText.replace(/\s+/g, ' ').trim();`

func TestE2EGenerationContextLatestSystemPrompt(t *testing.T) {
	e2e(t, useful(0), `After in-place compaction refreshes the system prompt, the context card shows only the latest one. The conversation /c/{{SLUG}}'s history, as the page loads it, has its original system prompt and then two refreshed copies, "Refreshed system prompt 1" and "Refreshed system prompt 2"; the page's live stream is cut off. "The card" is the element with data-testid "generation-context". 1. Navigate to /c/{{SLUG}}. 2. There should be exactly 1 element matching '[data-testid="generation-context"] > .system-prompt-view' (a direct child of the card). 3. Click the card's button (role "button", within the card) whose name contains "System Prompt:". 4. The card's ".system-prompt-text" should read exactly "Refreshed system prompt 2". 5. The card's ".model-bar" should be visible.`, func(s *shelley) {
		c := s.conversation("echo: refreshed context card", "")
		s.v("SLUG", c.Slug)
		var body map[string]any
		s.api("GET", "/api/conversation/"+c.ID, nil, &body)
		messages, _ := body["messages"].([]any)
		var original map[string]any
		for _, m := range messages {
			if m := m.(map[string]any); m["type"] == "system" {
				original = m
				break
			}
		}
		if original == nil {
			s.fail("no system message")
		}
		last := messages[len(messages)-1].(map[string]any)["sequence_id"].(float64)
		for revision := 1; revision <= 2; revision++ {
			m := make(map[string]any, len(original))
			for k, v := range original {
				m[k] = v
			}
			m["message_id"] = fmt.Sprintf("refreshed-system-%d", revision)
			m["sequence_id"] = last + float64(revision)
			m["llm_data"] = mustJSON(map[string]any{"Content": []any{map[string]any{"Type": 2, "Text": fmt.Sprintf("Refreshed system prompt %d", revision)}}})
			m["display_data"] = mustJSON(map[string]any{"tools": []any{}, "skills": []any{}})
			messages = append(messages, m)
		}
		body["messages"] = messages
		fixed, err := json.Marshal(body)
		s.check(err)
		s.route("/api/stream2", abort)
		s.route("GET /api/conversation/"+c.ID, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				// The spec's route matched the bare URL only.
				s.pass.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write(fixed)
		})
	})
}

func TestE2EGenerationContextOneCard(t *testing.T) {
	e2e(t, useful(0), `The model and system prompt share one expandable context card with vertically stacked metadata rows. The window starts 1000x800. "The card" is '[data-testid="generation-context"]'; "the model bar" is the card's descendant '.model-bar', nested inside '.system-prompt-header'. window.__promptButton() is the card's button whose name contains "System Prompt:"; window.__promptRow() is its system-prompt metadata row, not the model row; window.__promptText() is the button's innerText with collapsed whitespace.
1. Navigate to /c/{{SLUG}} and wait for data-testid "message-input" to be visible (allow 30s).
2. The card, model bar and prompt button should be visible. There must be exactly one '[data-testid="generation-context"] > .system-prompt-view'.
3. Eval /System Prompt:\s*\d+ tools?,\s*\d+ skills? Expand/.test(window.__promptText()) must return true. The button's accessible name must contain "Expand".
4. The model bar should contain "Model:" and must not contain "Reasoning".
5. Eval (() => { const cs = getComputedStyle(window.__promptButton()); return cs.boxShadow + ' ' + cs.borderLeftWidth; })(): exactly "none 0px".
6. Make the model name very long in one eval: document.querySelector('[data-testid="generation-context"] .model-bar-name').textContent = 'a-very-long-custom-model-name-'.repeat(12).
7. Eval (() => { const card = window.__card().getBoundingClientRect(); const p = window.__promptButton().getBoundingClientRect(); return p.width > 200 && p.right <= card.right + 1; })(): true.
8. The long name ellipsizes: eval (() => { const e = document.querySelector('[data-testid="generation-context"] .model-bar-name'); return e.scrollWidth > e.clientWidth; })(): true.
9. The reasoning suffix stays fully visible: eval (() => { const el = document.querySelector('[data-testid="generation-context"] .model-bar-reasoning'); const range = document.createRange(); range.selectNodeContents(el); const r = range.getBoundingClientRect(); const y = r.top + r.height / 2; return JSON.stringify([r.left + 1, r.right - 1].map((x) => document.elementFromPoint(x, y) === el)); })(): exactly "[true,true]".
10. Model and prompt rows are stacked and left-aligned: eval (() => { const m = window.__card().querySelector('.model-bar').getBoundingClientRect(); const p = window.__promptRow().getBoundingClientRect(); return p.top >= m.bottom - 1 && Math.abs(m.left - p.left) < 1; })(): true.
11. Set the viewport to 540x800. The prompt button should remain visible.
12. Record in one eval: window.__skills = Number(window.__promptText().match(/(\d+) skills?/)[1]); window.__tools = Number(window.__promptText().match(/(\d+) tools?/)[1]). Eval window.__skills > 0 && window.__tools > 0: true.
13. Click the prompt button. Eval /System Prompt:\s*\d+ tools?,\s*\d+ skills? Collapse/.test(window.__promptText()) until true, and check its accessible name contains "Collapse".
14. The card's '.system-prompt-content' should be visible. Eval window.__card().querySelectorAll('.system-prompt-skill-item').length === window.__skills && window.__card().querySelectorAll('.system-prompt-tool-item').length === window.__tools: true.
15. Find the '.system-prompt-skill-item' whose '.system-prompt-card-name' is exactly "commit-highlights". Click its '.system-prompt-card-summary'. Its '.system-prompt-card-detail' should be visible, contain "Source", and its first code element should contain "SKILL.md".
16. Click the first '.system-prompt-tool-item' card's '.system-prompt-card-summary'. Its '.system-prompt-card-detail' should be visible, contain "Source", and its first code element should contain "claudetool/".
17. The two metadata rows draw no surface: eval JSON.stringify([window.__card().querySelector('.model-bar'), window.__promptRow()].map((e) => { const s = getComputedStyle(e); return [s.backgroundColor, s.borderTopWidth, s.borderRightWidth, s.borderBottomWidth, s.borderLeftWidth].join(' '); })) must return exactly `+mustJSON(`["rgba(0, 0, 0, 0) 0px 0px 0px 0px","rgba(0, 0, 0, 0) 0px 0px 0px 0px"]`)+`.`, func(s *shelley) {
		s.viewport(1000, 800)
		s.initScript(generationContextPage)
		s.v("SLUG", s.conversation("echo: context card", "").Slug)
	})
}

// generationContextLooks measures each metadata row without including the
// other rows inside the shared prompt button.
const generationContextLooks = `window.__ctxText = ['font-family', 'font-size', 'font-weight', 'color'];
window.__ctxTile = ['width', 'height', 'background-color', 'border-radius', 'font-size'];
window.__ctxRow = (which) => which === 'model'
  ? document.querySelector('[data-testid="generation-context"] .model-bar')
  : window.__promptRow();
window.__ctxParts = (which) => {
  const row = window.__ctxRow(which);
  const norm = (s) => s.replace(/\s+/g, ' ').trim();
  const matches = [...row.querySelectorAll('*')].filter((e) => /^(Model|System Prompt):$/.test(norm(e.textContent)));
  const label = matches.find((e) => !matches.some((o) => o !== e && e.contains(o)));
  if (!label) throw new Error('no label in the ' + which + ' row');
  return { icon: row.querySelector("[aria-hidden='true']"), label, value: label.nextElementSibling };
};
window.__ctxLook = (which, part, props) => {
  const cs = getComputedStyle(window.__ctxParts(which)[part]);
  return JSON.stringify(Object.fromEntries(props.map((n) => [n, cs.getPropertyValue(n)])));
};
window.__ctxSpacing = (which) => {
  const { icon, label, value } = window.__ctxParts(which);
  const [i, l, v] = [icon, label, value].map((e) => e.getBoundingClientRect());
  return JSON.stringify([Math.round(l.left - i.right), Math.round(v.left - l.right)]);
};
window.__ctxCommaGaps = (which) => {
  const root = window.__ctxRow(which);
  const glyphs = [];
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const s = node.textContent || '';
    for (let i = 0; i < s.length; i++) {
      const range = document.createRange();
      range.setStart(node, i);
      range.setEnd(node, i + 1);
      const rect = range.getBoundingClientRect();
      if (rect.width > 0 && s[i].trim()) glyphs.push({ ch: s[i], rect });
    }
  }
  return glyphs.flatMap((g, i) => (g.ch === ',' && i > 0 ? [g.rect.left - glyphs[i - 1].rect.right] : []));
};`

func TestE2EGenerationContextSharedLook(t *testing.T) {
	e2e(t, useful(0), `The vertically stacked model and system prompt metadata rows share one look. The window starts 1400x800. The context card is '[data-testid="generation-context"]'; its model row is the descendant '.model-bar', and its prompt row is window.__promptRow(), the system-prompt metadata item inside the shared header button. Each row is [icon tile] [label] [value].
The page provides __ctxLook(which, part, props), the JSON computed styles of part 'icon', 'label' or 'value'; __ctxSpacing(which), the icon-to-label and label-to-value gaps; __ctxCommaGaps(which), the horizontal gap before each comma in that row; __ctxParts(which).label; and property lists __ctxText and __ctxTile. which is 'model' or 'prompt'.
1. Navigate to /c/{{SLUG}}. Both rows and the card's button whose name contains "System Prompt:" should be visible.
2. Each eval must return true: __ctxLook('model', 'label', __ctxText) === __ctxLook('prompt', 'label', __ctxText); __ctxLook('model', 'value', __ctxText) === __ctxLook('prompt', 'value', __ctxText); __ctxLook('model', 'icon', __ctxTile) === __ctxLook('prompt', 'icon', __ctxTile); __ctxSpacing('model') === __ctxSpacing('prompt').
3. Each row has exactly one comma, with no preceding space or flex gap. For which = 'model' then 'prompt', eval (() => { const g = __ctxCommaGaps(which); return g.length === 1 && Math.abs(g[0]) < 1; })() with which filled in; each must return true.
4. Eval /Model:\s*\S.*\S, \S+$/.test(document.querySelector('[data-testid="generation-context"] .model-bar').textContent.replace(/\s+/g, ' ').trim()): true.
5. Set the viewport to 390x800. Both rows should remain visible; phones keep the aligned labels rather than hiding them.
6. Retry this eval until true: __ctxParts('model').label.getBoundingClientRect().width > 1 && __ctxParts('prompt').label.getBoundingClientRect().width > 1 && __ctxLook('model', 'label', __ctxText) === __ctxLook('prompt', 'label', __ctxText) && __ctxLook('model', 'value', __ctxText) === __ctxLook('prompt', 'value', __ctxText) && __ctxLook('model', 'icon', __ctxTile) === __ctxLook('prompt', 'icon', __ctxTile) && __ctxSpacing('model') === __ctxSpacing('prompt').`, func(s *shelley) {
		s.viewport(1400, 800)
		s.initScript(generationContextPage + "\n" + generationContextLooks)
		s.v("SLUG", s.conversation("echo: context styles", "").Slug)
	})
}
