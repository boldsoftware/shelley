package server

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"shelley.exe.dev/db/generated"
)

func graphTestDraw(t *testing.T, dir string, target graphTarget, work []graphDrawn) graphDrawing {
	t.Helper()
	r := graphRepo{dir: dir}
	g, err := r.draw(t.Context(), target, work)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestResolveGraphEvidenceRecoversDeletedWorktree(t *testing.T) {
	t.Parallel()
	dir, base := graphTestRepo(t)
	worktree := filepath.Join(t.TempDir(), "worktree")
	runGit(t, dir, "worktree", "add", "-q", "-b", "feature", worktree, base)
	common, err := graphGit(t.Context(), worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "worktree", "remove", "-f", worktree)

	repos, missing := resolveGraphEvidence(t.Context(), []graphEvidence{
		{Dir: worktree}, // The chat's cwd hint comes before the recorded commit.
		{Dir: worktree, CommonDir: common, OID: base},
	})
	if missing != 0 || len(repos) != 1 || repos[0].dir != dir || len(repos[0].work) != 1 {
		t.Fatalf("repos = %+v, missing = %d", repos, missing)
	}
}

func TestChatGraphCapturedHomeCommit(t *testing.T) {
	dir, _ := graphTestRepo(t)
	t.Setenv("HOME", filepath.Dir(dir))
	oid := graphTestCommit(t, dir, "two\n", "Fix reconnect\nKeep the cursor")
	display := fmt.Sprintf(`[{"tool_use_id":"git","display":{"git_evidence":[{"worktree":%q,"commits":[{"oid":%q,"subject":"Fix reconnect"}]}]}}]`, dir, oid)
	row := generated.Message{Type: "user", SequenceID: 2, DisplayData: &display}
	for flags, output := range map[string]string{"-qm": "", "-m": "[main " + oid[:8] + "] Fix reconnect"} {
		var h graphHistory
		captured := h.capture("chat", row, true)["git"].GitEvidence
		h.addCommitOutput("chat", row, "git", "cd ~/"+filepath.Base(dir)+" && git commit "+flags+" x", output, "/", true, captured)
		repos, missing := resolveGraphEvidence(t.Context(), h.evidence)
		if len(h.evidence) != 1 || missing != 0 || len(repos) != 1 || len(repos[0].work) != 1 || repos[0].work[0].Subject != "Fix reconnect Keep the cursor" {
			t.Fatalf("%s: evidence %+v, repos %v, missing %d", flags, h.evidence, repos, missing)
		}
	}
	if repos, missing := resolveGraphEvidence(t.Context(), []graphEvidence{{Dir: dir, OID: oid, Subject: "Fix reconnect"}}); len(repos) != 0 || missing != 1 {
		t.Fatal("text evidence bypassed subject verification")
	}
}

func TestChatGraphIncompleteRepository(t *testing.T) {
	bad, _ := graphTestRepo(t)
	good, tip := graphTestRepo(t)
	next := graphTestCommit(t, bad, "two\n", "Second")
	blob := strings.TrimSpace(testGitOutput(t, bad, "rev-parse", "HEAD^:file"))
	path := filepath.Join(bad, ".git", "objects", blob[:2], blob[2:])
	if err := os.Rename(path, path+".missing"); err != nil {
		t.Fatal(err)
	}
	h := graphHistory{evidence: []graphEvidence{{Dir: bad, OID: next}, {Dir: good, OID: tip}}}
	s := Server{logger: slog.Default()}
	data, _, err := s.buildChatGraph(t.Context(), "chat", &h)
	if err != nil || data.Notice == "" || len(data.Graphs) != 2 || !data.Graphs[0].Commits[0].StatsUnavailable || data.Graphs[1].Commits[0].Added != 1 {
		t.Fatalf("graph: %+v, error: %v", data, err)
	}
}

func TestChatGraphDrawsSharedLandingOnce(t *testing.T) {
	t.Parallel()
	dir, base := graphTestRepo(t)
	first := graphTestCommit(t, dir, "two\n", "first copy")
	runGit(t, dir, "branch", "preview", first)
	runGit(t, dir, "reset", "-q", "--hard", base)
	second := graphTestCommit(t, dir, "two\n", "second copy")
	runGit(t, dir, "reset", "-q", "--hard", base)
	target := graphTarget{ref: "upstream/main", oid: graphTestCommit(t, dir, "two\n", "landing")}

	repos, missing := resolveGraphEvidence(t.Context(), []graphEvidence{
		{Dir: dir, OID: first[:8]},
		{Dir: dir, OID: second[:8]},
		{Dir: dir, OID: first},
		{Dir: dir, OID: "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"},
		{Dir: dir, OID: base, Subject: "mismatch", Quiet: true},
	})
	if missing != 1 || len(repos) != 1 || len(repos[0].work) != 2 {
		t.Fatalf("resolved %v, missing %d", repos, missing)
	}
	r := repos[0]
	work, err := r.commits(t.Context(), target, "chat")
	if err != nil {
		t.Fatal(err)
	}
	graph, err := r.draw(t.Context(), target, work)
	if err != nil {
		t.Fatal(err)
	}
	if len(work) != 3 || len(graph.Commits) != 4 {
		t.Fatalf("want two revisions, one landing and one base, got %+v", graph.Commits)
	}
	landing := graph.Commits[0]
	if landing.OID != target.oid || !landing.Main || landing.Subject != "landing" ||
		!slices.Contains(landing.Carries, first) || !slices.Contains(landing.Carries, second) {
		t.Fatalf("landing = %+v", landing)
	}
	if !slices.ContainsFunc(graph.Commits, func(c graphDrawn) bool {
		return c.OID == first && c.Branch == "preview" && c.Parent == base && c.Same
	}) {
		t.Fatalf("missing branch and base on original revision: %+v", graph.Commits)
	}
}

func TestChatGraphRewrites(t *testing.T) {
	dir, base := graphTestRepo(t)
	runGit(t, dir, "checkout", "-qb", "topic")
	first := graphTestCommit(t, dir, "original\n", "Feature")
	runGit(t, dir, "checkout", "main")
	if err := os.WriteFile(filepath.Join(dir, "other"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "other")
	main := graphTestCommit(t, dir, "one\n", "Advance main")
	runGit(t, dir, "checkout", "topic")
	runGit(t, dir, "rebase", "main")
	rebased := graphTestHead(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("revised\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "commit", "-a", "--amend", "-qm", "New title")
	amended := graphTestHead(t, dir)
	draw := func(branch string, ids ...string) map[string]graphDrawn {
		var work []graphDrawn
		for _, id := range ids {
			work = append(work, graphDrawn{OID: id, Branch: branch})
		}
		g := graphTestDraw(t, dir, graphTarget{ref: "origin/main", oid: main}, work)
		byID := map[string]graphDrawn{}
		for _, c := range g.Commits {
			byID[c.OID] = c
		}
		return byID
	}
	runGit(t, dir, "switch", "-qc", "follow", rebased)
	next := graphTestCommit(t, dir, "more\n", "Follow-up")
	runGit(t, dir, "switch", "topic")
	got := draw("topic", amended, rebased, first)
	if r := got[rebased].Rewrite; r == nil || r.From != first || r.Onto != main || !r.Target || !slices.Contains(got[rebased].Carries, first) {
		t.Fatalf("rebase: %+v", r)
	}
	if r := got[amended].Rewrite; r == nil || r.From != rebased || r.Onto != "" || got[amended].Parent != main || got[first].Parent != base {
		t.Fatalf("amend: %+v", r)
	}
	runGit(t, dir, "commit", "--amend", "-qm", "Final title")
	final := graphTestHead(t, dir)
	chain := draw("topic", next, first)
	if chain[next].Parent != rebased || chain[rebased].Rewrite == nil || chain[rebased].Rewrite.From != first || chain[rebased].Parent != main {
		t.Fatalf("missing intermediate rebase: %+v", chain)
	}
	gap := draw("topic", final, first)
	if gap[first].RebasedOnto != main || gap[final].Rewrite != nil || slices.Contains(gap[final].Carries, first) {
		t.Fatalf("lost rebase or invented an edge across missing drafts: %+v", gap)
	}
	compact := draw("topic", final, amended, rebased, first)
	if r := compact[final].Rewrite; r == nil || r.From != amended || compact[amended].Rewrite == nil || compact[amended].Rewrite.From != rebased || compact[rebased].Rewrite == nil ||
		compact[amended].SupersededBy != final || compact[rebased].SupersededBy != amended {
		t.Fatalf("consecutive amends: %+v", r)
	}
	runGit(t, dir, "branch", "-m", "archive/topic")
	runGit(t, dir, "switch", "-qc", "topic", first)
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Unrelated work")
	renamed := draw("topic", final, amended, rebased, first)
	if renamed[amended].SupersededBy != final || renamed[rebased].SupersededBy != amended || renamed[rebased].Rewrite == nil || renamed[rebased].Rewrite.From != first {
		t.Fatal("renaming and reusing a branch lost its prior amendments or rebase")
	}
	runGit(t, dir, "branch", "reset-only", first)
	runGit(t, dir, "branch", "-f", "reset-only", rebased)
	for _, row := range draw("reset-only", rebased, first) {
		if row.Rewrite != nil || row.RebasedOnto != "" || row.SupersededBy != "" {
			t.Fatalf("invented rewrite: %+v", row.Rewrite)
		}
	}
}

func TestChatGraphRebaseOntoLanding(t *testing.T) {
	dir, _ := graphTestRepo(t)
	runGit(t, dir, "switch", "-qc", "topic")
	original := graphTestCommit(t, dir, "feature\n", "Local")
	runGit(t, dir, "switch", "main")
	landed := graphTestCommit(t, dir, "feature\n", "Upstream")
	runGit(t, dir, "switch", "topic")
	runGit(t, dir, "rebase", "main")
	g := graphTestDraw(t, dir, graphTarget{ref: "upstream/main", oid: landed}, []graphDrawn{
		{OID: original, Branch: "topic", MatchOID: landed, Match: "equivalent"},
		{OID: landed, Branch: "upstream/main"},
	})
	tree := graphWorking{GitRoot: dir, Branch: "topic", Head: landed}
	tree.linkBranch(t.Context(), "", []graphDrawing{g}, true)
	if tree.Rebased || !slices.ContainsFunc(g.Commits, func(c graphDrawn) bool {
		return c.OID == original && c.RebasedOnto == landed
	}) {
		t.Fatalf("expected rebase on the source only: %+v %+v", tree, g.Commits)
	}
}

func TestChatGraphCombinedPatch(t *testing.T) {
	dir, base := graphTestRepo(t)
	runGit(t, dir, "checkout", "-qb", "topic")
	graphTestCommit(t, dir, "draft\n", "Start")
	old := graphTestCommit(t, dir, "done\n", "Finish")
	for _, contents := range []string{"done \n", "done\n"} {
		runGit(t, dir, "reset", "--hard", base)
		next := graphTestCommit(t, dir, contents, "Finish")
		g := graphTestDraw(t, dir, graphTarget{ref: "main", oid: base}, []graphDrawn{
			{OID: old, Branch: "topic"}, {OID: next, Branch: "topic"},
		})
		got := slices.ContainsFunc(g.Commits, func(c graphDrawn) bool {
			return c.OID == next && c.Rewrite != nil && c.Rewrite.Combined && c.Rewrite.From == old && slices.Contains(c.Carries, old)
		})
		if got != (contents == "done\n") {
			t.Fatalf("combined %q = %v", contents, got)
		}
		runGit(t, dir, "reset", "--hard", old)
	}
}

func TestChatGraphPatchCopies(t *testing.T) {
	dir, base := graphTestRepo(t)
	one := graphTestCommit(t, dir, "two\n", "Update")
	runGit(t, dir, "switch", "--detach", base)
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Advance")
	two := graphTestCommit(t, dir, "two\n", "Update")
	other := graphTestCommit(t, dir, "three\n", "Update")
	g := graphTestDraw(t, dir, graphTarget{}, []graphDrawn{{OID: one, Subject: "Update", Branch: "main"}, {OID: two, Subject: "Update", Branch: "topic"}, {OID: other, Subject: "Update"}})
	var copies int
	for _, c := range g.Commits {
		if c.CopyOf != "" {
			copies++
			if c.OID == other || c.CopyOf == other || c.Parent == c.CopyOf {
				t.Fatalf("incorrect patch copy: %+v", c)
			}
		}
	}
	if copies != 1 {
		t.Fatalf("wanted one copy, got %v", g.Commits)
	}
}

func TestChatGraphStashAndRefs(t *testing.T) {
	dir, base := graphTestRepo(t)
	old := graphTestCommit(t, dir, "saved\n", "Work")
	runGit(t, dir, "reset", "--soft", base)
	runGit(t, dir, "stash", "push", "-qm", "Unrelated title")
	stash := strings.TrimSpace(testGitOutput(t, dir, "rev-parse", "refs/stash"))
	tip := graphTestCommit(t, dir, "new\n", "Work")
	other := graphTestCommit(t, dir, "saved\n", "Same files, different parent")
	runGit(t, dir, "update-ref", "refs/remotes/origin/main", tip)
	runGit(t, dir, "update-ref", "refs/remotes/upstream/main", base)
	target, err := readGraphTarget(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	g := graphTestDraw(t, dir, target, []graphDrawn{{OID: other}, {OID: tip}, {OID: old}})
	got := map[string]graphDrawn{}
	for _, c := range g.Commits {
		got[c.OID] = c
	}
	if got[old].Stash != stash || got[other].Stash != "" || got[tip].AtRef != "origin/main" || got[base].AtRef != "upstream/main" {
		t.Fatalf("unexpected stash or refs: %+v", g.Commits)
	}
	runGit(t, dir, "stash", "drop", "-q")
	if next, err := readGraphTarget(t.Context(), dir); err != nil || next == target {
		t.Fatalf("stale target %+v: %v", next, err)
	}
}
