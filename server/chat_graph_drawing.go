package server

import (
	"cmp"
	"context"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// graphDrawing is one connected graph, children before parents.
type graphDrawing struct {
	GitRoot string       `json:"gitRoot"`
	Target  string       `json:"target"`
	Commits []graphDrawn `json:"commits"`
	partial bool
}

type graphAction struct {
	ID        string `json:"id"`
	ToolUseID string `json:"toolUseId,omitempty"`
	Label     string `json:"label"`
}

type graphDrawn struct {
	Stash        string `json:"stash,omitempty"`
	AtRef        string `json:"atRef,omitempty"`
	CopyOf       string `json:"copyOf,omitempty"`
	SupersededBy string `json:"supersededBy,omitempty"`
	RebasedOnto  string `json:"rebasedOnto,omitempty"`

	Rewrite  *graphRewrite `json:"rewrite,omitempty"`
	Actions  []graphAction `json:"actions,omitempty"`
	Checks   []graphCheck  `json:"checks,omitempty"`
	Merges   []string      `json:"merges,omitempty"`
	Chapter  *graphExcerpt `json:"chapter,omitempty"`
	OID      string        `json:"oid"`
	Subject  string        `json:"subject"`
	Detail   string        `json:"detail,omitempty"`
	Branch   string        `json:"branch,omitempty"`
	Added    int           `json:"added"`
	Removed  int           `json:"removed"`
	Main     bool          `json:"main,omitempty"` // on the target's first-parent path
	Base     bool          `json:"base,omitempty"` // only shows where a branch started
	Same     bool          `json:"same,omitempty"` // identical patch to the commit carrying it
	Match    string        `json:"match,omitempty"`
	MatchOID string        `json:"matchOid,omitempty"`

	StatsUnavailable bool `json:"statsUnavailable,omitempty"`

	// Parent is the nearest drawn first-parent ancestor, Skipped the commits
	// between them.
	Parent  string `json:"parent,omitempty"`
	Skipped int    `json:"skipped,omitempty"`
	// Carries are commits whose changes are in this one without being ancestors.
	Carries []string `json:"carries,omitempty"`

	Related *graphExcerpt `json:"related,omitempty"`
	Quote   *graphExcerpt `json:"quote,omitempty"`
	Shots   []string      `json:"shots,omitempty"`
	Result  *graphExcerpt `json:"result,omitempty"`

	recorded int64
	when     int64
}

type graphLogEntry struct {
	tree    string
	parents []string
	subject string
	when    int64
}

type graphAncestry struct {
	log      map[string]graphLogEntry
	patches  map[string]*graphPatch
	drafts   map[string]string
	rewrites map[string]*graphRewrite
	rebases  map[string]string
	main     map[string]bool
}

func (a graphAncestry) parent(oid string) string {
	if ps := a.log[oid].parents; len(ps) > 0 {
		return ps[0]
	}
	return ""
}

func readGraphAncestry(ctx context.Context, root, target string, oids []string) (graphAncestry, error) {
	a := graphAncestry{log: make(map[string]graphLogEntry), main: make(map[string]bool)}
	args := append([]string{"log", "--topo-order", "--no-notes", "-n", "20000", "--format=%H%x00%P%x00%ct%x00%T%x00%s"}, oids...)
	if target != "" {
		args = append(args, target)
	}
	out, err := graphGit(ctx, root, append(args, "--")...)
	if err != nil {
		return a, err
	}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(line, "\x00", 5)
		if len(f) != 5 {
			continue
		}
		when, _ := strconv.ParseInt(f[2], 10, 64)
		a.log[f[0]] = graphLogEntry{f[3], strings.Fields(f[1]), f[4], when}
	}
	for oid := target; oid != ""; oid = a.parent(oid) {
		a.main[oid] = true
	}
	return a, nil
}

func (r *graphRepo) draw(ctx context.Context, target graphTarget, work []graphDrawn) (graphDrawing, error) {
	root := r.dir
	graph := graphDrawing{GitRoot: root, Target: target.ref}
	revs := make([]string, len(work))
	var needed []string
	drafts := make(map[string][]string)
	for i, c := range work {
		revs[i] = c.OID
		if c.Match == "sourced" {
			needed = append(needed, c.OID, c.MatchOID)
		} else if c.MatchOID == "" && c.Subject != "" {
			drafts[c.Subject] = append(drafts[c.Subject], c.OID)
		}
	}
	a, err := readGraphAncestry(ctx, root, target.oid, revs)
	if err != nil {
		return graph, err
	}
	// Repeated subjects only narrow the comparison. Never connect copies by ancestry.
	for _, ids := range drafts {
		if len(ids) > 1 {
			needed = append(needed, ids...)
		}
	}
	a.patches = r.patches
	needed = slices.DeleteFunc(needed, func(id string) bool { return a.patches[id] != nil })
	if len(needed) > 0 {
		extra, partial, err := graphPatchesBounded(ctx, root, needed...)
		if err != nil {
			return graph, err
		}
		graph.partial = partial
		if extra != nil {
			maps.Copy(extra, a.patches)
			a.patches = extra
		}
	}
	a.drafts = make(map[string]string)
	a.rewrites, a.rebases = graphRewrites(ctx, root, work, a, target)
	graph.Commits = drawGraph(work, a)
	// Match the tracked snapshot and its base. Stash positions and messages can change.
	stashes := make(map[string]string)
	if target.stash != "" {
		out, err := graphGit(ctx, root, "stash", "list", "-64", "--format=%H %T %P")
		if err != nil {
			return graph, err
		}
		for line := range strings.SplitSeq(out, "\n") {
			if f := strings.Fields(line); len(f) >= 4 {
				key := f[1] + f[2]
				if stashes[key] == "" {
					stashes[key] = f[0]
				}
			}
		}
	}
	copies := make(map[string]string)
	for i := range graph.Commits {
		c := &graph.Commits[i]
		switch c.OID {
		case target.oid:
			c.AtRef = target.ref
		case target.originMain:
			c.AtRef = "origin/main"
		}
		if entry := a.log[c.OID]; !c.Base && len(entry.parents) == 1 && entry.tree != a.log[entry.parents[0]].tree {
			c.Stash = stashes[entry.tree+entry.parents[0]]
		}
		if c.Main || c.SupersededBy != "" || (c.Match != "" && c.Match != "absorbed") {
			continue
		}
		if p := a.patches[c.OID]; p != nil && !p.unsupported && p.id != "" {
			key := p.id + "\x00" + c.MatchOID + "\x00" + c.Subject
			if first := copies[key]; first == "" {
				copies[key] = c.OID
			} else if r := a.rewrites[first]; (r == nil || r.From != c.OID) && !slices.Contains(c.Carries, first) {
				// Named copies stay visible with their own draft history.
				if len(c.Carries) == 0 || c.Branch != "" {
					c.CopyOf = first
				}
			}
		}
	}
	return graph, addGraphSizes(ctx, root, graph.Commits, a.patches)
}

func drawGraph(ordered []graphDrawn, a graphAncestry) []graphDrawn {
	nodes := map[string]*graphDrawn{}
	for _, c := range ordered {
		c.Subject = cmp.Or(c.Subject, a.log[c.OID].subject)
		c.Main, c.when = a.main[c.OID], a.log[c.OID].when
		c.RebasedOnto, c.SupersededBy = a.rebases[c.OID], a.drafts[c.OID]
		nodes[c.OID] = &c
	}
	for oid, n := range nodes {
		if from := nodes[n.MatchOID]; from != nil && from != n {
			from.Carries = append(from.Carries, oid)
			n.Same = n.Match == "equivalent"
			if n.Match == "sourced" {
				p, q := a.patches[oid], a.patches[from.OID]
				n.Same = p != nil && q != nil && p.id != "" && p.id == q.id
			}
		}
	}
	for id, r := range a.rewrites {
		if nodes[id] == nil {
			nodes[id] = &graphDrawn{OID: id, Subject: a.log[id].subject, Branch: nodes[r.From].Branch, when: a.log[id].when}
		}
	}
	// Connect the oldest visible node of each branch to its base on main.
	for _, n := range nodes {
		if !n.Main {
			oid := a.parent(n.OID)
			for oid != "" && nodes[oid] == nil && !a.main[oid] {
				oid = a.parent(oid)
			}
			if a.main[oid] && nodes[oid] == nil {
				nodes[oid] = &graphDrawn{OID: oid, Subject: a.log[oid].subject, Main: true, Base: true, when: a.log[oid].when}
			}
		}
	}
	for _, n := range nodes {
		slices.Sort(n.Carries)
		for oid, skipped := a.parent(n.OID), 0; oid != ""; oid, skipped = a.parent(oid), skipped+1 {
			if nodes[oid] != nil {
				n.Parent, n.Skipped = oid, skipped
				break
			}
		}
		// Follow each non-first-parent path until its nearest drawn ancestor.
		seen := map[string]bool{n.Parent: true}
		for i, parent := range a.log[n.OID].parents {
			if i == 0 {
				continue
			}
			queue := []string{parent}
			for len(queue) > 0 {
				oid := queue[0]
				queue = queue[1:]
				if seen[oid] {
					continue
				}
				seen[oid] = true
				if nodes[oid] == nil {
					queue = append(queue, a.log[oid].parents...)
				} else if !slices.Contains(n.Carries, oid) {
					n.Carries = append(n.Carries, oid)
					n.Merges = append(n.Merges, oid)
				}
			}
		}
	}
	for id, r := range a.rewrites {
		n := nodes[id]
		n.Rewrite = r
		if !slices.Contains(n.Carries, r.From) {
			n.Carries = append(n.Carries, r.From)
		}
	}
	// A replay on a new base can change the patch ID. Only fold an older
	// contribution if it repeats the edits of a verified amendment's source.
	for _, n := range nodes {
		if !n.Same || n.Branch == "" || n.Rewrite == nil || n.Rewrite.Combined || n.Rewrite.Onto != "" {
			continue
		}
		from := nodes[n.Rewrite.From]
		p := a.patches[from.OID]
		if p == nil || p.unsupported || p.distinctive < 2 || from.MatchOID != n.MatchOID {
			continue
		}
		for _, old := range nodes {
			q := a.patches[old.OID]
			if old.Match == "absorbed" && old.MatchOID == n.MatchOID && old.Branch == n.Branch && old.when < from.when &&
				a.parent(old.OID) != a.parent(from.OID) && old.SupersededBy == "" && q != nil && !q.unsupported && maps.Equal(p.lines, q.lines) {
				old.SupersededBy = from.OID
			}
		}
	}
	return orderGraph(nodes)
}

// orderGraph returns children before their drawn parents.
func orderGraph(nodes map[string]*graphDrawn) []graphDrawn {
	all := slices.SortedFunc(maps.Values(nodes), func(a, b *graphDrawn) int {
		return cmp.Or(cmp.Compare(b.when, a.when), strings.Compare(a.OID, b.OID))
	})
	// A landing and its branch rejoin. Search their shared history only once.
	reaches := func(from, to string) bool {
		seen := make(map[string]bool)
		stack := []string{from}
		for len(stack) > 0 {
			i := len(stack) - 1
			id := stack[i]
			stack = stack[:i]
			if id == to {
				return true
			}
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			n := nodes[id]
			stack = append(stack, n.Parent)
			stack = append(stack, n.Carries...)
		}
		return false
	}
	waiting := map[string]int{}
	for _, n := range all {
		waiting[n.Parent]++
		carries := n.Carries
		n.Carries = nil
		for _, c := range carries {
			if !reaches(c, n.OID) && !reaches(n.Parent, c) {
				n.Carries = append(n.Carries, c)
				waiting[c]++
			}
		}
	}
	out := make([]graphDrawn, 0, len(all))
	// Prefer continuing the last branch. Otherwise start the newest ready tip.
	var next *graphDrawn
	for len(out) < len(all) {
		if next == nil {
			next = all[slices.IndexFunc(all, func(c *graphDrawn) bool { return waiting[c.OID] == 0 })]
		}
		if next.Rewrite != nil && !slices.Contains(next.Carries, next.Rewrite.From) {
			next.Rewrite = nil
		}
		out = append(out, *next)
		waiting[next.OID] = -1
		parents := append([]string{next.Parent}, next.Carries...)
		next = nil
		for _, id := range parents {
			waiting[id]--
			if next == nil && waiting[id] == 0 {
				next = nodes[id]
			}
		}
	}
	return out
}

var graphOpening = regexp.MustCompile(`^(.{17,229}\.)(?: |$)`)

func graphDetail(body string) string {
	paragraph, rest, _ := strings.Cut(strings.TrimSpace(body), "\n\n")
	if strings.HasSuffix(paragraph, ":") && strings.HasPrefix(rest, "- ") {
		paragraph, _, _ = strings.Cut(rest[2:], "\n")
	}
	if strings.Contains(paragraph, "@") || strings.Contains(paragraph, "://") || graphPrivateText(paragraph) {
		return ""
	}
	return strings.TrimSpace(graphOpening.FindString(strings.Join(strings.Fields(paragraph), " ")))
}

// Partial overlap can explain a related change, never a landing. Require
// both path-specific additions and words from the upstream message.
func relatedGraphText(c *graphDrawn, notes []string, local, upstream *graphPatch) string {
	if local == nil || upstream == nil || local.unsupported || upstream.unsupported || local.distinctive < 3 {
		return ""
	}
	shared := 0
	for key := range local.lines {
		if upstream.lines[key] == 0 {
			continue
		}
		_, line, _ := strings.Cut(key, "\x00")
		if strings.HasPrefix(line, "+") && len(strings.TrimSpace(line[1:])) >= 16 {
			shared++
		}
	}
	if shared < 3 || shared*5 < local.distinctive {
		return ""
	}
	words := map[string]bool{}
	for _, word := range graphTopic.FindAllString(strings.ToLower(c.Subject+" "+c.Detail), -1) {
		words[word] = true
	}
	best, score := "", 2
	for _, note := range notes {
		hits := map[string]bool{}
		for _, word := range graphTopic.FindAllString(strings.ToLower(note), -1) {
			if words[word] {
				hits[word] = true
			}
		}
		if len(hits) > score {
			best, score = note, len(hits)
		}
	}
	return best
}

func addGraphSizes(ctx context.Context, root string, commits []graphDrawn, patches map[string]*graphPatch) error {
	notes := map[*graphDrawn][]string{}
	args := []string{"log", "--no-walk=unsorted", "--no-notes", "--numstat", "--no-renames", "--format=%x01%H%x00%b%x00"}
	byOID := make(map[string]*graphDrawn, len(commits))
	for i := range commits {
		c := &commits[i]
		if c.Base {
			continue
		}
		args = append(args, c.OID)
		byOID[c.OID] = c
	}
	if len(byOID) == 0 {
		return nil
	}
	out, err := graphGit(ctx, root, args...)
	if err != nil {
		for _, c := range byOID {
			c.StatsUnavailable = true
		}
		return err
	}
	for _, entry := range strings.Split(out, "\x01")[1:] {
		oid, rest, _ := strings.Cut(entry, "\x00")
		body, stats, _ := strings.Cut(rest, "\x00")
		c := byOID[oid]
		if c == nil {
			continue
		}
		c.Detail = graphDetail(body)
		if c.Main && len(c.Carries) > 0 && patches[oid] != nil {
			for paragraph := range strings.SplitSeq(body, "\n\n") {
				if len(notes[c]) >= 12 {
					break
				}
				if len(paragraph) > 2048 || strings.Contains(paragraph, "@") || strings.Contains(paragraph, "://") {
					continue
				}
				for sentence := range strings.SplitAfterSeq(strings.Join(strings.Fields(paragraph), " "), ". ") {
					if text := graphDetail(sentence); text != "" {
						notes[c] = append(notes[c], text)
					}
				}
			}
		}
		c.Added, c.Removed, _ = parseDiffStat(stats)
	}
	for i := range commits {
		c := &commits[i]
		if c.Main || c.Match != "" || c.CopyOf != "" || c.SupersededBy != "" || c.Rewrite != nil {
			continue
		}
		for land, lines := range notes {
			if land.when < c.when {
				continue
			}
			if text := relatedGraphText(c, lines, patches[c.OID], patches[land.OID]); text != "" {
				if c.Related != nil { // More than one possible match.
					c.Related = nil
					break
				}
				c.Related = &graphExcerpt{ID: land.OID, Text: text}
			}
		}
	}
	return nil
}
