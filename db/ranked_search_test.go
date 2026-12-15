package db

import (
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/llm"
)

// rankedFixture builds conversations for RankedSearch tests.
type rankedFixture struct {
	t  *testing.T
	db *DB
}

func (f rankedFixture) conv(slug string, opts ConversationOptions) string {
	f.t.Helper()
	var s *string
	if slug != "" {
		s = &slug
	}
	c, err := f.db.CreateConversation(f.t.Context(), s, true, nil, nil, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return c.ConversationID
}

func (f rankedFixture) subagent(slug, parent string) string {
	f.t.Helper()
	c, err := f.db.CreateSubagentConversation(f.t.Context(), slug, parent, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return c.ConversationID
}

// msg adds a message: from "user", "agent", "tool" (a tool result), "job"
// (a background job's notice), or "sender" (another conversation).
func (f rankedFixture) msg(conv, from, text string) {
	f.t.Helper()
	typ, content := MessageTypeUser, llm.Content{Type: llm.ContentTypeText, Text: text}
	var userData any
	switch from {
	case "agent":
		typ = MessageTypeAgent
	case "tool":
		content = llm.Content{Type: llm.ContentTypeToolResult, ToolUseID: "t1", ToolResult: []llm.Content{{Type: llm.ContentTypeText, Text: text}}}
	case "job":
		userData = map[string]any{"background_job_id": "j1", "command": "make", "Text": text}
	case "sender":
		userData = map[string]any{"sender_conversation_id": "c1", "sender_relationship": "subagent", "Text": text}
	}
	_, err := f.db.CreateMessage(f.t.Context(), CreateMessageParams{
		ConversationID: conv,
		Type:           typ,
		LLMData:        llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{content}},
		UserData:       userData,
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

// convAt imports a started conversation last updated at, which a
// conversation created here can't be: its updated_at is the time it was
// created.
func (f rankedFixture) convAt(slug string, at time.Time) string {
	f.t.Helper()
	return importConversationAt(f.t, f.db, slug, at).ConversationID
}

func (f rankedFixture) search(query string) []RankedConversation {
	f.t.Helper()
	res, err := f.db.RankedSearch(f.t.Context(), query, 20)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func rankedIDs(res []RankedConversation) []string {
	ids := make([]string, len(res))
	for i, r := range res {
		ids[i] = r.ConversationID
	}
	return ids
}

func newRankedFixture(t *testing.T) rankedFixture {
	db := setupTestDB(t)
	t.Cleanup(func() { db.Close() })
	f := rankedFixture{t, db}
	// Background, so that idf is positive: BM25 needs most messages not to match.
	other := f.conv("other", ConversationOptions{})
	for _, text := range []string{"lorem ipsum", "dolor sit amet", "consectetur adipiscing", "sed do eiusmod", "tempor incididunt", "ut labore"} {
		f.msg(other, "user", text)
	}
	return f
}

func TestRankedSearchFieldWeights(t *testing.T) {
	f := newRankedFixture(t)
	tool := f.convAt("a", time.Now().Add(-time.Hour))
	f.msg(tool, "tool", "the pelican flies")
	agent := f.convAt("b", time.Now().Add(-time.Hour))
	f.msg(agent, "agent", "the pelican flies")
	user := f.conv("c", ConversationOptions{})
	f.msg(user, "user", "the pelican flies")
	// Machines' messages in the user's place.
	job := f.convAt("d", time.Now())
	f.msg(job, "job", "the pelican flies")
	sender := f.convAt("e", time.Now())
	f.msg(sender, "sender", "the pelican flies")
	slug := f.conv("pelican-notes", ConversationOptions{})
	f.msg(slug, "agent", "nothing to see")
	both := f.conv("pelican-plans", ConversationOptions{})
	f.msg(both, "user", "the pelican flies")

	// sender ties agent, and job tool: the newer first.
	res := f.search("pelican")
	if got, want := rankedIDs(res), []string{both, slug, user, sender, agent, job, tool}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	for i, field := range []string{"slug", "slug", "user", "agent", "agent", "tool", "tool"} {
		if got := res[i].Matches[0].Field; got != field {
			t.Errorf("result %d matched %q, want %q", i, got, field)
		}
	}
	if m := res[2].Matches[0]; m.Snippet != "the "+SnippetMarkStart+"pelican"+SnippetMarkEnd+" flies" {
		t.Errorf("user match %+v", m)
	}
	if res[1].Matches[0].Snippet != "pelican-notes" || len(res[1].Matches) != 1 {
		t.Errorf("slug matches %+v", res[1].Matches)
	}
	if !(res[0].Score > res[1].Score && res[1].Score > res[2].Score && res[2].Score > res[4].Score && res[4].Score > res[6].Score) {
		t.Errorf("scores not decreasing: %+v", res)
	}

	// A user's text can't pass for a tool's output.
	lookalike := f.conv("", ConversationOptions{})
	f.msg(lookalike, "user", `{"Role":0,"Content":[{"ID":"","Type":6,"Text":"heron"}]}`)
	if res := f.search("heron"); len(res) != 1 || res[0].Matches[0].Field != "user" {
		t.Errorf("lookalike %+v", res)
	}
}

func TestRankedSearchTerms(t *testing.T) {
	f := newRankedFixture(t)
	bay := f.conv("", ConversationOptions{})
	f.msg(bay, "user", "a pelican by the bay")
	f.msg(bay, "user", "a pelican") // does not match both terms
	partial := f.conv("pelican-notes", ConversationOptions{})
	dry := f.conv("vm-backup-dry-run-estimate", ConversationOptions{})
	pe := f.conv("pe-ratio", ConversationOptions{})
	// So that no term is common (see rankedCommonShare).
	filler := f.conv("", ConversationOptions{})
	for range 10 {
		f.msg(filler, "user", "filler")
	}

	// Every term must match, in one message or in the slug.
	if got := rankedIDs(f.search("pelican bay")); !slices.Equal(got, []string{bay}) {
		t.Errorf("pelican bay: %v, want [bay %s] (not partial %s)", got, bay, partial)
	}
	// Longer terms match prefixes; short ones, whole words, whatever
	// punctuation they come with.
	if got := rankedIDs(f.search("pelic")); !slices.Equal(got, []string{partial, bay}) {
		t.Errorf("pelic: %v", got)
	}
	if got := rankedIDs(f.search("pe")); !slices.Equal(got, []string{pe}) {
		t.Errorf("pe: %v, want only %s", got, pe)
	}
	if got := f.search("pel"); len(got) != 0 {
		t.Errorf("pel matched %v", rankedIDs(got))
	}
	if got := rankedIDs(f.search("pe++")); !slices.Equal(got, []string{pe}) {
		t.Errorf("pe++: %v, want only %s", got, pe)
	}
	// A term with punctuation is a phrase, in slugs too; one without
	// tokens is dropped.
	if got := rankedIDs(f.search("backup dry-run - esti")); !slices.Equal(got, []string{dry}) {
		t.Errorf("backup dry-run: %v, want %s", got, dry)
	}
	if got := f.search("backup run-dry"); len(got) != 0 {
		t.Errorf("run-dry matched %v", rankedIDs(got))
	}
	if got := f.search(" - "); len(got) != 0 {
		t.Errorf("punctuation matched %v", rankedIDs(got))
	}
	// Terms count once, and only the first rankedMaxTerms.
	if got := rankedIDs(f.search("pelican pelican bay")); !slices.Equal(got, []string{bay}) {
		t.Errorf("pelican pelican bay: %v", got)
	}
	if got := rankedIDs(f.search("a pelican by the bay pelic pelica peli nowhere")); !slices.Equal(got, []string{bay}) {
		t.Errorf("more than %d terms: %v", rankedMaxTerms, got)
	}
	if got := ftsTerms("Pelican pelican, PELICAN pelic"); len(got) != 2 {
		t.Errorf("terms %+v, want pelican and pelic", got)
	}
	// FTS5 syntax is quoted.
	if got := f.search(`pelican" OR "x NEAR(`); len(got) != 0 {
		t.Errorf("FTS5 syntax matched %v", rankedIDs(got))
	}
}

// A term in many messages is left out when the query has a rarer one.
func TestRankedSearchCommonTerms(t *testing.T) {
	f := newRankedFixture(t)
	common := f.conv("", ConversationOptions{})
	for _, text := range []string{"the cat", "the dog", "the bird"} {
		f.msg(common, "user", text+" the1 the2 the3 the4 the5 the6 the7 the8")
	}
	pie := f.conv("", ConversationOptions{})
	f.msg(pie, "user", "pelican pie")

	if got := rankedIDs(f.search("the pelican")); !slices.Equal(got, []string{pie}) {
		t.Errorf("the pelican: %v, want %s", got, pie)
	}
	if got := rankedIDs(f.search("the")); !slices.Equal(got, []string{common}) {
		t.Errorf("the: %v, want %s", got, common)
	}
	// Common terms are left out before the query is cut to rankedMaxTerms.
	if got := rankedIDs(f.search("the the1 the2 the3 the4 the5 the6 the7 the8 pelican")); !slices.Equal(got, []string{pie}) {
		t.Errorf("many terms: %v, want %s", got, pie)
	}
}

// Each match has its own message's snippet.
func TestRankedSearchSnippets(t *testing.T) {
	f := newRankedFixture(t)
	c := f.conv("", ConversationOptions{})
	f.msg(c, "user", "find the pelican by the pier")
	for range 10 { // rowids apart, as 2 and 12
		f.msg(c, "agent", "nothing")
	}
	f.msg(c, "tool", "pelican count: 3")
	res := f.search("pelican")
	if len(res) != 1 {
		t.Fatalf("results %+v", res)
	}
	want := []RankedMatch{
		{Field: "user", Snippet: "find the " + SnippetMarkStart + "pelican" + SnippetMarkEnd + " by the pier"},
		{Field: "tool", Snippet: SnippetMarkStart + "pelican" + SnippetMarkEnd + " count: 3"},
	}
	if got := res[0].Matches; !slices.EqualFunc(got, want, func(a, b RankedMatch) bool { return a.Field == b.Field && a.Snippet == b.Snippet }) {
		t.Errorf("matches %+v, want %+v", got, want)
	}
}

func TestRankedSearchSubagentsAndState(t *testing.T) {
	f := newRankedFixture(t)
	parent := f.conv("parent", ConversationOptions{})
	child := f.subagent("child", parent)
	grandchild := f.subagent("grandchild", child)
	f.msg(grandchild, "user", "look for the pelican") // written by child
	if err := f.db.SetConversationAgentWorking(t.Context(), grandchild, true); err != nil {
		t.Fatal(err)
	}
	archived := f.conv("pelican-archive", ConversationOptions{})
	if _, err := f.db.ArchiveConversation(t.Context(), archived); err != nil {
		t.Fatal(err)
	}
	search := f.conv("pelican-search", ConversationOptions{Kind: "search"})
	f.msg(search, "user", "pelican")

	res := f.search("pelican")
	if got, want := rankedIDs(res), []string{archived, parent}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v (not search %s)", got, want, search)
	}
	if !res[0].Archived || res[0].Working || res[1].Archived || !res[1].Working {
		t.Errorf("state %+v", res)
	}
	if m := res[1].Matches; len(m) != 1 || m[0].Field != "agent" || m[0].Snippet != "look for the "+SnippetMarkStart+"pelican"+SnippetMarkEnd {
		t.Errorf("subagent matches %+v", m)
	}
}

func TestRankedSearchBreadthRecencyLimits(t *testing.T) {
	f := newRankedFixture(t)
	now := time.Now()
	old := f.convAt("", now.Add(-48*time.Hour))
	f.msg(old, "user", "pelican")
	newer := f.convAt("", now.Add(-24*time.Hour))
	f.msg(newer, "user", "pelican")
	many := f.convAt("", now.Add(-72*time.Hour))
	for range 6 {
		f.msg(many, "user", "pelican")
	}

	// More matching messages rank higher; equal scores go to the newest.
	res := f.search("pelican")
	if got, want := rankedIDs(res), []string{many, newer, old}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	if len(res[0].Matches) != rankedSnippets || res[1].Score != res[2].Score {
		t.Errorf("results %+v", res)
	}
	// Breadth counts only a little: less than twice one message's score.
	if res[0].Score >= 2*res[1].Score {
		t.Errorf("six messages score %v, one %v", res[0].Score, res[1].Score)
	}

	limited, err := f.db.RankedSearch(t.Context(), "pelican", 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := rankedIDs(limited); !slices.Equal(got, []string{many}) {
		t.Errorf("limit 1: %v", got)
	}
}

func TestRankedSearchSnippetsStripCitations(t *testing.T) {
	f := newRankedFixture(t)
	c := f.conv("", ConversationOptions{})
	f.msg(c, "agent", strings.Repeat("filler words here ", 20)+"the pelican\ue200cite\ue202turn0\ue201 flies")
	res := f.search("pelican")
	if len(res) != 1 {
		t.Fatalf("results %+v", res)
	}
	s := res[0].Matches[0].Snippet
	if !strings.HasPrefix(s, "...") || !strings.Contains(s, SnippetMarkStart+"pelican"+SnippetMarkEnd) || strings.ContainsRune(s, '\ue200') {
		t.Errorf("snippet %q", s)
	}
}

// A conversation titled with every term outranks any that only mentions
// them, however often.
func TestRankedSearchTitleFirst(t *testing.T) {
	f := newRankedFixture(t)
	chatty := f.conv("", ConversationOptions{})
	for range 3 {
		f.msg(chatty, "user", "backups backups backups")
	}
	titled := f.convAt("backups", time.Now().Add(-time.Hour))
	f.msg(titled, "agent", "nothing to see")
	if got, want := rankedIDs(f.search("backups")), []string{titled, chatty}; !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
