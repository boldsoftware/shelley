package claudetool

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"shelley.exe.dev/claudetool/bashkit"
)

func TestChatGraphCaptureCommits(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(dir, name string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(dir, "add", name)
		runGit(dir, "commit", "-qm", name)
		return runGit(dir, "rev-parse", "HEAD")
	}
	runGit(root, "init", "-q", "-b", "main")
	runGit(root, "config", "user.name", "Test")
	runGit(root, "config", "user.email", "test@example.com")
	runGit(root, "config", "core.logAllRefUpdates", "true")
	base := commit(root, "one")
	common := runGit(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	runGit(root, "checkout", "-qb", "upstream")
	upstream := commit(root, "two")
	runGit(root, "checkout", "-q", "main")

	observe := func(command, wd string) func(bool) []GitEvidence {
		_, commits, _ := bashkit.GitDirsAndCommits(command, wd, "")
		return observeJob(t.Context(), commits)
	}
	finish := observe("git merge --ff-only upstream && git commit -qm three && git commit -qm four", root)
	runGit(root, "merge", "--ff-only", "upstream")
	three := commit(root, "three")
	four := commit(root, "four")
	assertCommits := func(got []GitEvidence, want ...GitEvidenceCommit) {
		t.Helper()
		if len(got) != 1 || got[0].Unresolved || got[0].CommonDir != common || !slices.Equal(got[0].Commits, want) {
			t.Fatalf("evidence = %+v, want commits %+v", got, want)
		}
	}
	assertCommits(finish(true), GitEvidenceCommit{OID: three, Subject: "three", Branch: "main"}, GitEvidenceCommit{OID: four, Subject: "four", Branch: "main"})

	newDir := filepath.Join(filepath.Dir(root), "new-worktree")
	finish = observe("git worktree add "+newDir+" && cd "+newDir+" && git cherry-pick "+upstream+" "+three, root)
	runGit(root, "worktree", "add", "-b", "new-worktree", newDir, base)
	runGit(newDir, "cherry-pick", upstream, three)
	pickedTwo := runGit(newDir, "rev-parse", "HEAD^")
	pickedThree := runGit(newDir, "rev-parse", "HEAD")
	assertCommits(finish(true), GitEvidenceCommit{OID: pickedTwo, Subject: "two", Branch: "new-worktree", Action: "Cherry-picked"}, GitEvidenceCommit{OID: pickedThree, Subject: "three", Branch: "new-worktree", Action: "Cherry-picked"})

	first := observe("git commit -qm five", root)
	second := observe("git commit -qm six", root)
	commit(root, "five")
	for _, closeJob := range []func(bool) []GitEvidence{first, second} {
		got := closeJob(true)
		if len(got) != 1 || !got[0].Unresolved || len(got[0].Commits) != 0 {
			t.Fatalf("overlapping job evidence = %+v, want unresolved", got)
		}
	}
}
