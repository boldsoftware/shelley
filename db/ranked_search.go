package db

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

// RankedMatch is one place a RankedConversation matched: its slug, or a
// message written by the user, by an agent, or by a tool. Snippet marks
// matched terms with SnippetMarkStart and SnippetMarkEnd.
type RankedMatch struct {
	Field   string `json:"field"`
	Snippet string `json:"snippet"`
	rowid   int64  // the message's, 0 for the slug
}

// RankedConversation is a top-level conversation found by RankedSearch:
// its list row, as ListConversations has it, and how it matched.
type RankedConversation struct {
	ConversationListItem
	// LastAttentionAt is as the list has it (see ConversationAttention).
	LastAttentionAt int64 `json:"last_attention_at,omitempty"`
	// Working is whether it or one of its subagents is working.
	Working bool          `json:"working"`
	Score   float64       `json:"score"`
	Matches []RankedMatch `json:"matches"`
}

// Ranking constants; see RankedSearch.
const (
	// rankedHitLimit is how many of the best matching messages count:
	// those of every conversation that could rank, but for very common
	// terms. Reading them costs about 0.3 s, warm, on a 7 GB database.
	rankedHitLimit     = 5000
	rankedSlugWeight   = 5.0
	rankedMessageDecay = 0.5
	rankedSnippets     = 2
	// A term in more than rankedCommonShare of messages, as "the", is left
	// out if the query has a rarer one: it says little and costs most.
	rankedCommonShare = 0.2
	rankedMaxTerms    = 8
	// A term whose last word is this long is a prefix. Shorter prefixes,
	// as "res", can stand for most of the index, and cost seconds.
	rankedPrefixRunes = 4
)

var rankedFieldWeights = map[string]float64{"user": 1, "agent": 0.5, "tool": 0.2}

// rankedSearches holds the one RankedSearch at a time: on a big database a
// search keeps a reader busy for a second or so, and the pool has few.
var rankedSearches = make(chan struct{}, 1)

// RankedSearch finds the top-level conversations, archived or not, that best
// match query, best first, at most limit.
//
// A message matches if it contains every term (but common ones, see
// rankedCommonShare, and only the first rankedMaxTerms of the rest); a term
// whose last word has rankedPrefixRunes matches it as a prefix. Its score is
// FTS5's BM25 divided by the query's total idf, which makes it a weighted
// mean of saturated term frequencies (comparable across databases), times
// its field's weight: user 1, agent 0.5, tool output 0.2. A user message in
// a subagent conversation was written by an agent, and subagents' messages
// count toward their top-level conversation.
//
// A conversation scores rankedSlugWeight times the idf share of the terms
// its slug contains, plus its messages' scores, best first, decayed 1, 1/2,
// 1/4, and so on: breadth counts, but less than double. A message scores
// under FTS5's k1+1 = 2.2, and rankedSlugWeight is over twice that: a slug
// with every term ranks above any conversation that only mentions them. A
// conversation without matching messages needs every term in its slug.
// Ties go to the most recently updated. Only the best rankedHitLimit
// messages count. Ask Shelley's search conversations are left out.
func (db *DB) RankedSearch(ctx context.Context, query string, limit int) ([]RankedConversation, error) {
	terms := ftsTerms(query)
	if len(terms) == 0 || limit <= 0 {
		return nil, nil
	}
	select {
	case rankedSearches <- struct{}{}:
		defer func() { <-rankedSearches }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var results []RankedConversation
	err := db.pool.Rx(ctx, func(ctx context.Context, rx *Rx) error {
		q := generated.New(rx.Conn())
		rows, err := q.RankedSearchRowCount(ctx)
		if err != nil {
			return err
		}
		counts := make([]int64, len(terms))
		for i, t := range terms {
			if counts[i], err = q.RankedSearchTermCount(ctx, &t.match); err != nil {
				return err
			}
		}
		var rare []ftsTerm
		var rareCounts []int64
		for i, t := range terms {
			if float64(counts[i]) <= rankedCommonShare*float64(rows) {
				rare, rareCounts = append(rare, t), append(rareCounts, counts[i])
			}
		}
		if len(rare) > 0 {
			terms, counts = rare, rareCounts
		}
		terms, counts = terms[:min(len(terms), rankedMaxTerms)], counts[:min(len(counts), rankedMaxTerms)]
		idf := make([]float64, len(terms))
		var idfSum float64
		matches := make([]string, len(terms))
		for i, t := range terms {
			// FTS5's own idf, floored the same way.
			idf[i] = max(math.Log((float64(rows)-float64(counts[i])+0.5)/(float64(counts[i])+0.5)), 1e-6)
			idfSum += idf[i]
			matches[i] = t.match
		}
		match := strings.Join(matches, " AND ")
		hits, err := q.RankedSearchHits(ctx, generated.RankedSearchHitsParams{FtsMatch: &match, HitLimit: rankedHitLimit})
		if err != nil {
			return err
		}
		convs, err := q.RankedSearchConversations(ctx)
		if err != nil {
			return err
		}
		results = rankConversations(terms, idf, idfSum, hits, convs, limit)
		if err := listItems(ctx, q, results); err != nil {
			return err
		}
		// Snippets, of only the messages shown: one FTS5 pass.
		var rowids []*int64
		for _, r := range results {
			for _, m := range r.Matches {
				if m.rowid != 0 {
					rowids = append(rowids, &m.rowid)
				}
			}
		}
		if len(rowids) == 0 {
			return nil
		}
		snippets, err := q.RankedSearchSnippets(ctx, generated.RankedSearchSnippetsParams{
			MarkStart:     SnippetMarkStart,
			MarkEnd:       SnippetMarkEnd,
			FtsMatch:      &match,
			MessageRowids: rowids,
		})
		if err != nil {
			return err
		}
		byRowid := make(map[int64]string, len(snippets))
		for _, s := range snippets {
			// The FTS5 text comes from raw message JSON, so it has
			// citation markers; strip them before centering (see
			// SearchConversationsFTS).
			byRowid[s.MessageRowid] = centerOnMark(llm.StripInlineCitationMarkers(s.Snippet), 120)
		}
		for _, r := range results {
			for i, m := range r.Matches {
				if m.rowid != 0 {
					r.Matches[i].Snippet = byRowid[m.rowid]
				}
			}
		}
		return nil
	})
	return results, err
}

// listItems fills in the list rows of results, and their attention.
func listItems(ctx context.Context, q *generated.Queries, results []RankedConversation) error {
	if len(results) == 0 {
		return nil
	}
	ids := make([]string, len(results))
	for i, r := range results {
		ids[i] = r.ConversationID
	}
	working, err := workingSubagents(ctx, q)
	if err != nil {
		return err
	}
	rows, err := q.ListConversationsByID(ctx, ids)
	if err != nil {
		return err
	}
	attention, err := q.ConversationAttention(ctx, ids)
	if err != nil {
		return err
	}
	items := make(map[string]ConversationListItem, len(rows))
	for _, r := range rows {
		item, err := newConversationListItem(r.Conversation, r.PreviewPacked, r.MaxSequenceID, r.ParticipantsJson, r.SubagentCount, r.RunningBackgroundJobs, r.Awaiting, working)
		if err != nil {
			return err
		}
		items[item.ConversationID] = item
	}
	marked := make(map[string]int64, len(attention))
	for _, a := range attention {
		marked[a.ConversationID] = a.MarkedAt
	}
	for i := range results {
		item, ok := items[results[i].ConversationID]
		if !ok {
			return fmt.Errorf("conversation %s not listed", results[i].ConversationID)
		}
		results[i].ConversationListItem = item
		results[i].LastAttentionAt = marked[item.ConversationID]
	}
	return nil
}

type ftsTerm struct {
	words  []string // its tokens, lowercased
	prefix bool
	match  string // an FTS5 phrase
}

// ftsTerms splits query on white space into FTS5 phrases, each once, at
// most twice rankedMaxTerms: prefixes if their last token has
// rankedPrefixRunes. It drops words without tokens, which would match
// nothing.
func ftsTerms(query string) []ftsTerm {
	var terms []ftsTerm
	for _, f := range strings.Fields(query) {
		t := ftsTerm{words: tokens(f)}
		if len(t.words) == 0 {
			continue
		}
		t.prefix = utf8.RuneCountInString(t.words[len(t.words)-1]) >= rankedPrefixRunes
		t.match = `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
		if t.prefix {
			t.match += "*"
		}
		if !slices.ContainsFunc(terms, func(u ftsTerm) bool { return slices.Equal(u.words, t.words) && u.prefix == t.prefix }) {
			terms = append(terms, t)
		}
	}
	return terms[:min(len(terms), 2*rankedMaxTerms)]
}

// tokens splits s into lowercase runs of letters and digits, roughly as
// FTS5's unicode61 tokenizer does.
func tokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// in reports whether words contain t's tokens in a row, the last as a
// prefix if t is one: whether FTS5 would match t in words, without stemming.
func (t ftsTerm) in(words []string) bool {
	n := len(t.words)
	for i := 0; i+n <= len(words); i++ {
		ok := true
		for j, w := range t.words {
			if j == n-1 && t.prefix {
				ok = strings.HasPrefix(words[i+j], w)
			} else {
				ok = words[i+j] == w
			}
			if !ok {
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

type rankedHit struct {
	score float64
	match RankedMatch
}

func rankConversations(terms []ftsTerm, idf []float64, idfSum float64, hits []generated.RankedSearchHitsRow, rows []generated.RankedSearchConversationsRow, limit int) []RankedConversation {
	convs := make(map[string]*generated.RankedSearchConversationsRow, len(rows))
	for i := range rows {
		convs[rows[i].ConversationID] = &rows[i]
	}
	// root finds a conversation's top-level conversation. The depth bound
	// guards against a parent cycle.
	root := func(c *generated.RankedSearchConversationsRow) *generated.RankedSearchConversationsRow {
		for range 32 {
			if c.ParentConversationID == nil {
				return c
			}
			parent := convs[*c.ParentConversationID]
			if parent == nil {
				return nil
			}
			c = parent
		}
		return nil
	}
	working := map[string]bool{}
	for i := range rows {
		if rows[i].AgentWorking {
			if r := root(&rows[i]); r != nil {
				working[r.ConversationID] = true
			}
		}
	}

	found := map[string][]rankedHit{}
	for _, h := range hits {
		c := convs[h.ConversationID]
		if c == nil {
			continue
		}
		r := root(c)
		if r == nil {
			continue
		}
		field := h.Field
		if field == "user" && c.ParentConversationID != nil {
			field = "agent"
		}
		weight := rankedFieldWeights[field]
		found[r.ConversationID] = append(found[r.ConversationID], rankedHit{
			score: -h.Score / idfSum * weight,
			match: RankedMatch{Field: field, rowid: h.MessageRowid},
		})
	}

	var results []RankedConversation
	for i := range rows {
		c := &rows[i]
		if c.ParentConversationID != nil || c.SearchKind != 0 {
			continue
		}
		messages := found[c.ConversationID]
		var slugIDF float64
		slugAll := true
		if c.Slug != nil {
			words := tokens(*c.Slug)
			for j, t := range terms {
				if t.in(words) {
					slugIDF += idf[j]
				} else {
					slugAll = false
				}
			}
		}
		if len(messages) == 0 && (c.Slug == nil || !slugAll) {
			continue
		}
		// To find and order it by; listItems reads its row.
		result := RankedConversation{
			ConversationListItem: ConversationListItem{Conversation: generated.Conversation{
				ConversationID: c.ConversationID,
				UpdatedAt:      c.UpdatedAt,
			}},
			Working: working[c.ConversationID],
			Score:   rankedSlugWeight * slugIDF / idfSum,
			Matches: []RankedMatch{},
		}
		if slugIDF > 0 {
			result.Matches = append(result.Matches, RankedMatch{Field: "slug", Snippet: *c.Slug})
		}
		slices.SortStableFunc(messages, func(a, b rankedHit) int { return cmp.Compare(b.score, a.score) })
		weight := 1.0
		for j, m := range messages {
			result.Score += weight * m.score
			weight *= rankedMessageDecay
			if j < rankedSnippets {
				result.Matches = append(result.Matches, m.match)
			}
		}
		results = append(results, result)
	}
	slices.SortFunc(results, func(a, b RankedConversation) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	return results[:min(len(results), limit)]
}
