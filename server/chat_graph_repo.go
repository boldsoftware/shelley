package server

import (
	"cmp"
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type graphRepo struct {
	dir     string
	work    []graphEvidence
	patches map[string]*graphPatch
}
type graphTarget struct{ ref, oid, originMain, stash string }

func graphGitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0")
	return cmd
}

func graphGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := graphGitCommand(ctx, dir, args...).Output()
	return strings.TrimSuffix(string(out), "\n"), err
}

// A worktree path can be deleted or reused by a different repository.
func graphSurvivingCheckout(ctx context.Context, common string) string {
	worktrees, err := graphGit(ctx, common, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(worktrees, "\x00") {
		candidate, ok := strings.CutPrefix(line, "worktree ")
		if !ok || !filepath.IsAbs(candidate) || candidate == common {
			continue
		}
		found, err := graphGit(ctx, candidate, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err == nil && found == common {
			return candidate
		}
	}
	return ""
}

// A deleted worktree may have left its objects in another checkout. Never
// resolve a short ID across multiple possible repositories.
func resolveGraphEvidence(ctx context.Context, evidence []graphEvidence) ([]*graphRepo, int) {
	dirs := map[string]*graphRepo{}
	byCommon := map[string]*graphRepo{}
	var repos []*graphRepo
	register := func(dir, common string) *graphRepo {
		if byCommon[common] == nil {
			r := &graphRepo{dir: dir}
			byCommon[common] = r
			repos = append(repos, r)
		}
		return byCommon[common]
	}
	for _, ev := range evidence {
		if ev.Machine != "" || !filepath.IsAbs(ev.Dir) {
			continue
		}
		if _, ok := dirs[ev.Dir]; ok || len(dirs) >= 64 {
			continue
		}
		dirs[ev.Dir] = nil
		info, err := graphGit(ctx, ev.Dir, "rev-parse", "--show-toplevel", "--path-format=absolute", "--git-common-dir")
		if root, common, ok := strings.Cut(info, "\n"); err == nil && ok && filepath.IsAbs(root) && filepath.IsAbs(common) {
			dirs[ev.Dir] = register(root, common)
		}
	}
	// Only look for a replacement when no surviving checkout was seen in chat.
	for _, ev := range evidence {
		common := ev.CommonDir
		if _, tried := byCommon[common]; tried || ev.Machine != "" || !filepath.IsAbs(common) || len(byCommon) >= 64 {
			continue
		}
		byCommon[common] = nil
		if dir := graphSurvivingCheckout(ctx, common); dir != "" {
			register(dir, common)
		}
	}
	// Git emits each commit once per log. Keep different abbreviations
	// in separate batches so %S identifies the exact ID Git resolved.
	type batch struct {
		repo  *graphRepo
		width int
	}
	batches := map[batch]map[string][]int{}
	missing := 0
	var pending []int
	for i, ev := range evidence {
		if ev.OID == "" && !ev.Unresolved {
			continue
		}
		known := dirs[ev.Dir]
		if ev.CommonDir != "" {
			known = byCommon[ev.CommonDir]
		}
		if ev.Unresolved || ev.Machine != "" || !validCommitHash(ev.OID) || ev.CommonDir != "" && known == nil {
			missing++
			continue
		}

		pending = append(pending, i)
		for _, r := range repos {
			if known != nil && known != r {
				continue
			}
			key := batch{r, len(ev.OID)}
			if batches[key] == nil {
				batches[key] = map[string][]int{}
			}
			batches[key][ev.OID] = append(batches[key][ev.OID], i)
		}
	}
	matches := map[int]graphCandidate{}
	for b, ids := range batches {
		b.repo.resolve(ctx, ids, evidence, matches)
	}
	for _, i := range pending {
		ev, m := evidence[i], matches[i]
		if m.repo == nil {
			if !ev.Quiet {
				missing++
			}
			continue
		}
		if !slices.ContainsFunc(m.repo.work, func(item graphEvidence) bool { return item.OID == m.oid }) {
			ev.OID, ev.Subject, ev.Branch = m.oid, m.subject, cmp.Or(ev.Branch, m.branch)
			m.repo.work = append(m.repo.work, ev)
		}
	}
	return slices.DeleteFunc(repos, func(r *graphRepo) bool { return len(r.work) == 0 }), missing
}

type graphCandidate struct {
	repo                 *graphRepo
	oid, subject, branch string
}

func (r *graphRepo) resolve(ctx context.Context, ids map[string][]int, evidence []graphEvidence, matches map[int]graphCandidate) {
	cmd := graphGitCommand(ctx, r.dir, "log", "--no-walk=unsorted", "--ignore-missing", "--no-notes", "--no-color", "--source",
		"--decorate=short", "--decorate-refs=refs/heads/*", "--format=%S%x00%H%x00%ct%x00%D%x00%s", "--stdin")
	var input strings.Builder
	for id := range ids {
		input.WriteString(id + "^{commit}\n")
	}
	cmd.Stdin = strings.NewReader(input.String())
	out, err := cmd.Output()
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		f := strings.SplitN(line, "\x00", 5)
		if len(f) != 5 {
			continue
		}
		id := strings.TrimSuffix(f[0], "^{commit}")
		oid, branch, subject := f[1], f[3], f[4]
		// Multiple branch tips cannot identify a checkout.
		if strings.Contains(branch, ", ") {
			branch = ""
		}
		if !strings.HasPrefix(oid, id) {
			continue
		}
		when, err := strconv.ParseInt(f[2], 10, 64)
		for _, i := range ids[id] {
			ev := evidence[i]
			// Reflog subjects stop at the first newline. Git's %s joins the paragraph.
			exact := ev.Captured && id == oid && filepath.IsAbs(ev.Dir)
			if !exact && ev.Subject != "" && subject != ev.Subject ||
				ev.Quiet && (err != nil || when > ev.Time+1 || ev.Time-when > 120) {
				continue
			}
			if _, ambiguous := matches[i]; ambiguous {
				matches[i] = graphCandidate{}
			} else {
				matches[i] = graphCandidate{r, oid, subject, branch}
			}
		}
	}
}

// Compare against a local tracking ref. A graph read never contacts a remote.
func readGraphTarget(ctx context.Context, dir string) (graphTarget, error) {
	refs := []string{"upstream/HEAD", "upstream/main", "upstream/master", "origin/HEAD", "origin/main", "origin/master"}
	args := []string{"for-each-ref", "--format=%(refname) %(objectname) %(symref:strip=2)", "refs/stash"}
	for _, ref := range refs {
		args = append(args, "refs/remotes/"+ref)
	}
	out, err := graphGit(ctx, dir, args...)
	if err != nil {
		return graphTarget{}, err
	}
	targets := map[string]graphTarget{}
	for line := range strings.SplitSeq(out, "\n") {
		name, rest, _ := strings.Cut(line, " ")
		oid, sym, _ := strings.Cut(rest, " ")
		name = strings.TrimPrefix(name, "refs/remotes/")
		targets[name] = graphTarget{ref: cmp.Or(sym, name), oid: oid}
	}
	target := graphTarget{originMain: targets["origin/main"].oid, stash: targets["refs/stash"].oid}
	for _, ref := range refs {
		if t, ok := targets[ref]; ok {
			target.ref, target.oid = t.ref, t.oid
			break
		}
	}
	return target, nil
}

// Keep each recorded revision and add each distinct upstream landing once.
// The drawing uses Git ancestry for bases and intervening commits.
func (r *graphRepo) commits(ctx context.Context, target graphTarget, chat string) ([]graphDrawn, error) {
	oids := make([]string, len(r.work))
	for i, w := range r.work {
		oids[i] = w.OID
	}
	matches, err := r.landings(ctx, target.oid, oids)
	var commits []graphDrawn
	seen := make(map[string]bool)
	for _, w := range slices.Backward(r.work) {
		m := matches[w.OID]
		c := w.commit(chat)
		c.MatchOID, c.Match = m.OID, m.Kind
		if m.Kind == "ancestor" {
			c.Branch = target.ref
		}
		commits = append(commits, c)
		seen[w.OID] = true
	}
	for _, c := range commits {
		if c.MatchOID != "" && !seen[c.MatchOID] {
			commits = append(commits, graphDrawn{OID: c.MatchOID, Branch: target.ref})
			seen[c.MatchOID] = true
		}
	}
	return commits, err
}
