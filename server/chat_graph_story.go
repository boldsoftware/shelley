package server

import (
	"context"
	"slices"
	"strings"
)

// Only Git's branch reflog establishes a rewrite. Never infer one from a
// similar diff, a repeated title, or a branch moving to a different base.
type graphRewrite struct {
	Combined bool   `json:"combined,omitempty"`
	From     string `json:"from"`
	Target   bool   `json:"target,omitempty"`
	Onto     string `json:"onto,omitempty"`
}

func graphRewrites(ctx context.Context, root string, work []graphDrawn, a graphAncestry, target graphTarget) (map[string]*graphRewrite, map[string]string) {
	branches := map[string]map[string]bool{}
	landings := map[string]string{}
	for _, c := range work {
		if c.Branch == "" || c.Branch == target.ref || c.Match == "ancestor" {
			continue
		}
		if branches[c.Branch] == nil {
			branches[c.Branch] = map[string]bool{}
		}
		branches[c.Branch][c.OID] = true
		if a.main[c.MatchOID] {
			landings[c.OID] = c.MatchOID
		}
	}
	rewrites := map[string]*graphRewrite{}
	rebasedOnto := map[string]string{}
	// A rename moves the reflog too. The old name can already refer to
	// unrelated work, so read each stretch of history separately.
	refs := map[string]string{}
	for branch, seen := range branches {
		if branch != "detached HEAD" && (len(seen) > 1 || len(landings) > 0 || len(branches["detached HEAD"]) > 0) {
			refs["refs/heads/"+branch] = branch
		}
	}
	if len(refs) == 0 {
		return rewrites, rebasedOnto
	}
	const renamed = "Branch: renamed refs/heads/"
	renames, _ := graphGit(ctx, root, "reflog", "show", "--glob=refs/heads/*", "--grep-reflog=^"+renamed, "--format=%gD%x00%gs")
	for line := range strings.SplitSeq(renames, "\n") {
		ref, msg, _ := strings.Cut(line, "\x00")
		old, _, ok := strings.Cut(strings.TrimPrefix(msg, renamed), " to refs/heads/")
		if ok && refs["refs/heads/"+old] != "" {
			refs[ref] = old
		}
	}
	for ref, branch := range refs {
		seen := branches[branch]
		log, err := graphGit(ctx, root, "reflog", "show", "-128", "--format=%H%x00%gs", ref)
		if err != nil {
			continue // Deleted branches can still have drawn commits.
		}
		if strings.Contains(ref, "@{") {
			first, rest, _ := strings.Cut(log, "\n")
			if !strings.Contains(first, "\x00"+renamed+branch+" to refs/heads/") {
				continue
			}
			log = rest
		}
		var id, action, replacement string
		amended := false
		for line := range strings.SplitSeq(log, "\n") {
			prev, msg, _ := strings.Cut(line, "\x00")
			if strings.HasPrefix(msg, renamed) {
				break
			}
			// A reset followed by a fresh commit can flatten a stack onto a new base.
			if replacement != "" && seen[prev] && rewrites[replacement] == nil && combinedGraphPatch(ctx, root, a, prev, replacement) {
				rewrites[replacement] = &graphRewrite{From: prev, Combined: true}
			}
			replacement = ""
			if seen[id] && strings.HasPrefix(action, "commit:") && strings.HasPrefix(msg, "reset: ") && a.parent(id) == prev && a.main[prev] {
				replacement = id
			}
			amend := strings.HasPrefix(action, "commit (amend):")
			if seen[prev] && prev != id && rewrites[id] == nil {
				r := &graphRewrite{From: prev}
				if onto, ok := strings.CutPrefix(action, "rebase (finish): refs/heads/"+branch+" onto "); ok && validCommitHash(onto) {
					if seen[id] || branches["detached HEAD"][id] || interveningRebase(a, seen, id) {
						r.Onto, r.Target = onto, onto == target.oid
						rewrites[id] = r
					} else if amended || (id == onto && landings[prev] == id) {
						// An amendment hid the new tip, or Git dropped a patch already upstream.
						rebasedOnto[prev] = onto
					}
				} else if seen[id] && amend && a.log[id].parents != nil && slices.Equal(a.log[prev].parents, a.log[id].parents) {
					// Every link orders drafts even when their Git timestamps are equal.
					a.drafts[prev] = id
					rewrites[id] = r
				}
			}
			amended = amend && (seen[id] || amended)
			id, action = prev, msg
		}
	}
	return rewrites, rebasedOnto
}

// Require matching net edits, including whitespace. The reset alone proves nothing.
func combinedGraphPatch(ctx context.Context, root string, a graphAncestry, old, next string) bool {
	base := old
	for !a.main[base] {
		if len(a.log[base].parents) != 1 {
			return false
		}
		base = a.parent(base)
	}
	if old == base || a.parent(old) == base || len(a.log[next].parents) != 1 {
		return false
	}
	patchID := func(start, end string) string {
		diff := graphGitCommand(ctx, root, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", start, end, "--")
		out := cappedBuffer{max: 16 << 20}
		diff.Stdout = &out
		if diff.Run() != nil || out.over {
			return ""
		}
		id := graphGitCommand(ctx, root, "patch-id", "--verbatim")
		id.Stdin = &out.buf
		b, err := id.Output()
		if err != nil {
			return ""
		}
		return string(b)
	}
	want := patchID(a.parent(next), next)
	return want != "" && want == patchID(base, old)
}

// The chat may have recorded the next commit but missed the rebased tip.
func interveningRebase(a graphAncestry, seen map[string]bool, tip string) bool {
	if a.main[tip] || a.log[tip].subject == "" || graphPrivateText(a.log[tip].subject) {
		return false
	}
	for id := range seen {
		for p := a.parent(id); p != "" && !seen[p] && !a.main[p]; p = a.parent(p) {
			if p == tip {
				return true
			}
		}
	}
	return false
}
