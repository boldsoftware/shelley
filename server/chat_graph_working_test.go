package server

import (
	"os"
	"strings"
	"testing"
)

func graphTestPreview(t *testing.T, dir string, graphs []graphDrawing) graphWorking {
	t.Helper()
	tree := graphWorking{GitRoot: dir, Branch: "preview", Head: graphTestHead(t, dir)}
	tree.linkBranch(t.Context(), "", graphs, true)
	return tree
}

func TestChatGraphLinkedWorktreeHead(t *testing.T) {
	repo, anchor := graphTestRepo(t)
	dir := t.TempDir()
	runGit(t, repo, "worktree", "add", "-q", "-b", "preview", dir)
	common := strings.TrimSpace(testGitOutput(t, dir, "rev-parse", "--path-format=absolute", "--git-common-dir"))
	graphs := []graphDrawing{{GitRoot: repo, Commits: []graphDrawn{{OID: anchor, Branch: "preview"}}}}
	checkout := func(common string) graphWorking {
		tree := graphWorking{GitRoot: dir, Branch: "preview", Worktree: true, Head: graphTestHead(t, dir)}
		tree.linkBranch(t.Context(), common, graphs, true)
		return tree
	}
	if got := checkout(common); got.Anchor != anchor || got.TipAncestor != "" {
		t.Fatalf("clean branch at chat commit: %+v", got)
	}
	runGit(t, dir, "commit", "--allow-empty", "-qm", "External update")
	update := graphTestHead(t, dir)
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Follow-up")
	got := checkout(common)
	if got.GraphRoot != repo || got.Anchor != anchor || got.TipAncestor != anchor || got.TipGap != 1 || len(graphs[0].Commits) != 1 {
		t.Fatalf("live commits should stay separate from chat work: %+v", got)
	}
	graphs[0].Commits[0].Branch = "upstream/main"
	if got := checkout(common); got.TipAncestor != anchor || got.TipGap != 1 || got.Anchor != "" {
		t.Fatalf("missing checkout ancestry across branch names: %+v", got)
	}
	graphs[0].Commits[0].Branch = "preview"
	if other := checkout(t.TempDir()); other.Anchor != "" || other.GraphRoot != "" {
		t.Fatal("branch name and history do not identify the same repository")
	}
	runGit(t, repo, "commit", "--allow-empty", "-qm", "Unrelated")
	graphs[0].Commits[0].OID = graphTestHead(t, repo)
	if other := checkout(common); other.Anchor != "" || other.Rebased {
		t.Fatal("branch name alone does not establish ancestry")
	}

	graphs[0].Commits[0].OID = update
	runGit(t, dir, "rebase", "main")
	got = checkout(common)
	if got.GraphRoot != repo || !got.Rebased || got.Anchor != "" || got.TipAncestor != "" {
		t.Fatalf("rebased tip must stay visible without claiming ancestry: %+v", got)
	}
	runGit(t, dir, "reset", "--soft", "main")
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Combined work")
	got = checkout(common)
	if got.GraphRoot != repo || !got.Rebased || got.Head == update || got.Anchor != "" {
		t.Fatalf("squashed tip should retain rebase evidence: %+v", got)
	}
}

func TestChatGraphWorktreeComparison(t *testing.T) {
	repo, base := graphTestRepo(t)
	dir := t.TempDir()
	runGit(t, repo, "worktree", "add", "-q", "--detach", dir, base)
	writeFile(t, repo+"/other", "same\n")
	runGit(t, repo, "add", "other")
	tip := graphTestCommit(t, repo, "new\n", "Both files")
	runGit(t, dir, "restore", "--source="+tip, "--staged", "--worktree", "--", ".")
	parent, patch := graphComparisonStats(t.Context(), repo, "show", "--format=%P", tip)
	if parent != base {
		t.Fatalf("parent %s, want %s", parent, base)
	}
	compare := func() *graphComparison {
		status := strings.TrimSuffix(testGitOutput(t, dir, "status", "--porcelain=v2", "--branch"), "\n")
		return graphWorking{GitRoot: dir}.compareTip(t.Context(), status, tip, patch)
	}
	if got := compare(); got == nil || *got != (graphComparison{OID: tip}) {
		t.Fatalf("identical: %+v", got)
	}
	writeFile(t, dir+"/file", "draft\n")
	if got := compare(); got == nil || *got != (graphComparison{OID: tip, File: "file", Added: 1, Removed: 1}) {
		t.Fatalf("draft: %+v", got)
	}
	writeFile(t, dir+"/file", "binary\x00")
	if compare() != nil {
		t.Fatal("binary counted as a text match")
	}
	writeFile(t, dir+"/file", "new\n")
	writeFile(t, dir+"/untracked", "unrelated\n")
	if compare() != nil {
		t.Fatal("untracked edit hidden")
	}
}

func TestChatGraphLiveAmendments(t *testing.T) {
	dir, base := graphTestRepo(t)
	runGit(t, dir, "switch", "-qc", "preview")
	source := graphTestCommit(t, dir, "two\n", "Chat change")
	graphs := []graphDrawing{{GitRoot: dir, Commits: []graphDrawn{{OID: source, Branch: "preview"}, {OID: base, Branch: "preview"}}}}
	checkout := func() graphWorking {
		return graphTestPreview(t, dir, graphs)
	}
	runGit(t, dir, "commit", "--amend", "--allow-empty", "-qm", "Draft")
	draft := graphTestHead(t, dir)
	if err := os.WriteFile(dir+"/file", []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "file")
	runGit(t, dir, "commit", "--amend", "-qm", "Current")
	got := checkout()
	if got.Anchor != source || len(got.Amendments) != 2 || got.Amendments[0].OID != got.Head || got.Amendments[0].Added != 1 || got.Amendments[1].OID != draft || len(graphs[0].Commits) != 2 || got.TipAncestor != "" {
		t.Fatalf("expected both live drafts, newest first, separate from chat evidence: %+v", got)
	}
	amended := got.Head
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Later")
	runGit(t, dir, "commit", "--amend", "--allow-empty", "-qm", "Later edited")

	runGit(t, dir, "commit", "--allow-empty", "-qm", "Follow-up")
	got = checkout()
	if got.Anchor != source || len(got.Amendments) != 2 || got.Amendments[0].OID != amended || got.TipAncestor != amended || got.TipGap != 1 || got.HistoryNotice != "" {
		t.Fatalf("follow-ups must stay separate from the amended chat commit: %+v", got)
	}
	graphs[0].Commits = graphs[0].Commits[:1]
	runGit(t, dir, "reset", "--soft", draft)
	runGit(t, dir, "commit", "--amend", "-qm", "After reset")
	if got = checkout(); got.Anchor != "" || len(got.Amendments) != 0 {
		t.Fatal("cannot cross a reset")
	}
	runGit(t, dir, "reflog", "expire", "--expire=all", "refs/heads/preview")
	if got = checkout(); got.Anchor != "" || got.GraphRoot != dir || got.HistoryNotice == "" {
		t.Fatal("expired history should leave a separate tip")
	}
}

func TestChatGraphDetachedTip(t *testing.T) {
	repo, base := graphTestRepo(t)
	runGit(t, repo, "switch", "--detach", base)
	source := graphTestCommit(t, repo, "feature\n", "Feature")
	runGit(t, repo, "switch", "main")
	runGit(t, repo, "commit", "--allow-empty", "-qm", "Advance")
	runGit(t, repo, "switch", "--detach", source)
	runGit(t, repo, "rebase", "main")
	head := graphTestHead(t, repo)
	checkout := func() graphWorking {
		tree := graphWorking{GitRoot: repo, Branch: "(detached)", Head: head}
		tree.linkBranch(t.Context(), "", []graphDrawing{{GitRoot: repo, Commits: []graphDrawn{{OID: source, Branch: "detached HEAD"}}}}, true)
		return tree
	}
	if got := checkout(); got.Anchor != source || !got.SamePatch || got.TipAncestor != "" {
		t.Fatalf("detached rebase: %+v", got)
	}
	runGit(t, repo, "switch", "--detach", source)
	runGit(t, repo, "switch", "--detach", head)
	if got := checkout(); got.Anchor != "" || got.SamePatch {
		t.Fatalf("checkout alone must not imply a rebase: %+v", got)
	}
}

func TestChatGraphRebasedAmendments(t *testing.T) {
	dir, _ := graphTestRepo(t)
	runGit(t, dir, "switch", "-qc", "preview")
	source := graphTestCommit(t, dir, "two\n", "Original")
	runGit(t, dir, "commit", "--amend", "-qm", "Edited")
	edited := graphTestHead(t, dir)
	runGit(t, dir, "switch", "main")
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Advance")
	base := graphTestHead(t, dir)
	runGit(t, dir, "switch", "preview")
	runGit(t, dir, "rebase", "main")
	replayed := graphTestHead(t, dir)
	graphs := []graphDrawing{{GitRoot: dir, Commits: []graphDrawn{{OID: source, Branch: "preview"}}}}
	check := func() graphWorking {
		return graphTestPreview(t, dir, graphs)
	}
	if got := check(); got.Anchor != source || len(got.Amendments) != 2 {
		t.Fatalf("replayed tip: %+v", got)
	}
	runGit(t, dir, "commit", "--amend", "-qm", "Latest")
	got := check()
	if got.Anchor != source || len(got.Amendments) != 3 || got.Amendments[0].OID != got.Head ||
		got.Amendments[1].OID != replayed || got.Amendments[1].Rewrite == nil || got.Amendments[1].Rewrite.From != edited ||
		got.Amendments[1].Rewrite.Onto != base || got.Amendments[2].OID != edited {
		t.Fatalf("lost rebase between edits: %+v", got)
	}
	// An extra commit after a replay is not another revision of the chat work.
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Other work")
	if later := check(); later.Anchor != source || later.TipGap != 0 || later.TipAncestor != got.Head || len(later.Amendments) == 0 || later.Amendments[0].OID != got.Head {
		t.Fatalf("misattributed follow-up: %+v", later)
	}
	runGit(t, dir, "switch", "main")
	runGit(t, dir, "commit", "--allow-empty", "-qm", "Advance again")
	runGit(t, dir, "switch", "preview")
	runGit(t, dir, "rebase", "main")
	if later := check(); later.Anchor != "" || len(later.Amendments) != 0 {
		t.Fatalf("unverified stack: %+v", later)
	}
}
