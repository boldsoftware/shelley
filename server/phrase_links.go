package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmtext "github.com/yuin/goldmark/text"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

// maxPhraseLinkMatches caps the messages listed in an ambiguous phrase link.
const maxPhraseLinkMatches = 8

// phraseLinkRE matches the assistant's `[label](:?"exact phrase")` syntax.
var (
	phraseLinkRE                = regexp.MustCompile(`\[([^\[\]\n]+)\]\(:\?"([^"\n]+)"\)`)
	resolvedPhraseDestinationRE = regexp.MustCompile(`\]\(#phrase-links(?:-m-[a-zA-Z0-9]{8}){2,8}(?:\?q=[^)\s]*)?\)`)
)

// freezePhraseLinks rewrites phrase links in an assistant message into
// permanent hrefs, resolved against the prior visible user/assistant text of
// the conversation:
//
//	one match   [label](/c/<conversation-id>#m-<id8>)
//	no match    label
//	many        [label](#phrase-links-m-<id8>-m-<id8>...?q=<phrase>)
//
// Links inside code blocks and code spans are left alone.
func (s *Server) freezePhraseLinks(ctx context.Context, conversationID string, message llm.Message) llm.Message {
	if message.Role != llm.MessageRoleAssistant || message.ErrorType != llm.ErrorTypeNone {
		return message
	}
	content := append([]llm.Content(nil), message.Content...)
	var history []phraseSource
	loaded := false
	for i, c := range content {
		if c.Type != llm.ContentTypeText || !phraseLinkRE.MatchString(c.Text) {
			continue
		}
		if !loaded {
			var err error
			if history, err = s.phraseSources(ctx, conversationID); err != nil {
				s.logger.Warn("Failed to resolve earlier mentions", "conversation_id", conversationID, "error", err)
			}
			loaded = true
		}
		content[i].Text = rewritePhraseLinks(c.Text, conversationID, history)
	}
	message.Content = content
	return message
}

type phraseSource struct {
	frag, text string
}

// phraseSources returns the visible user/assistant text of the conversation, newest first.
func (s *Server) phraseSources(ctx context.Context, conversationID string) ([]phraseSource, error) {
	rows, err := s.db.ListMessages(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	var out []phraseSource
	for i := len(rows) - 1; i >= 0; i-- {
		m := rows[i]
		if m.ExcludedFromContext || m.LlmData == nil ||
			(m.Type != string(db.MessageTypeUser) && m.Type != string(db.MessageTypeAgent)) {
			continue
		}
		var lm llm.Message
		if err := json.Unmarshal([]byte(*m.LlmData), &lm); err != nil {
			return nil, fmt.Errorf("decode message %s: %w", m.MessageID, err)
		}
		// A phrase used as a link destination is not itself a mention in
		// the conversation. This also lets users experiment with the syntax.
		text := phraseSearchText(messageText(lm))
		out = append(out, phraseSource{fragPrefix(m.MessageID), text})
	}
	return out, nil
}

func phraseSearchText(text string) string {
	text = phraseLinkRE.ReplaceAllString(text, "$1")
	return resolvedPhraseDestinationRE.ReplaceAllString(text, "]")
}

// fragPrefix is the UI's #m-<id8> fragment for a message id.
func fragPrefix(id string) string {
	var b strings.Builder
	for _, r := range id {
		if r < 128 && (r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
			if b.Len() == 8 {
				break
			}
		}
	}
	return b.String()
}

func rewritePhraseLinks(text, conversationID string, history []phraseSource) string {
	src := []byte(text)
	var code [][2]int
	_ = ast.Walk(goldmark.New().Parser().Parse(gmtext.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.(type) {
		case *ast.FencedCodeBlock, *ast.CodeBlock:
			if l := n.Lines(); l.Len() > 0 {
				code = append(code, [2]int{l.At(0).Start, l.At(l.Len() - 1).Stop})
			}
		case *ast.CodeSpan:
			if c := n.FirstChild(); c != nil {
				if first, ok := c.(*ast.Text); ok {
					last := n.LastChild().(*ast.Text)
					code = append(code, [2]int{first.Segment.Start, last.Segment.Stop})
				}
			}
		}
		return ast.WalkContinue, nil
	})
	inCode := func(pos int) bool {
		for _, r := range code {
			if pos >= r[0] && pos < r[1] {
				return true
			}
		}
		return false
	}
	var out strings.Builder
	last := 0
	for _, m := range phraseLinkRE.FindAllSubmatchIndex(src, -1) {
		if inCode(m[0]) {
			continue
		}
		label, phrase := text[m[2]:m[3]], text[m[4]:m[5]]
		folded := regexp.MustCompile("(?i)" + regexp.QuoteMeta(phrase))
		var exact, other []string
		for _, h := range history {
			if strings.Contains(h.text, phrase) {
				exact = append(exact, "m-"+h.frag)
			} else if folded.MatchString(h.text) {
				other = append(other, "m-"+h.frag)
			}
		}
		frags := append(exact, other...)
		out.WriteString(text[last:m[0]])
		last = m[1]
		switch {
		case len(frags) == 0:
			out.WriteString(label)
		case len(frags) == 1:
			fmt.Fprintf(&out, "[%s](/c/%s#%s)", label, conversationID, frags[0])
		default:
			frags = frags[:min(len(frags), maxPhraseLinkMatches)]
			fmt.Fprintf(&out, "[%s](#phrase-links-%s?q=%s)", label, strings.Join(frags, "-"), url.QueryEscape(phrase))
		}
	}
	out.WriteString(text[last:])
	return out.String()
}
