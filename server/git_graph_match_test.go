package server

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func graphTestRepo(t *testing.T) (string, string) {
	t.Helper()
	repo := t.TempDir()
	runGit(t, repo, "init", "-q", "-b", "main")
	runGit(t, repo, "config", "user.name", "Graph Test")
	runGit(t, repo, "config", "user.email", "graph@example.com")
	return repo, graphTestCommit(t, repo, "one\n", "base")
}

func graphTestCommit(t *testing.T, repo, contents, message string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "file"), []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "add", "file")
	runGit(t, repo, "commit", "-qm", message)
	return graphTestHead(t, repo)
}

func graphTestHead(t *testing.T, repo string) string {
	t.Helper()
	return strings.TrimSpace(testGitOutput(t, repo, "rev-parse", "HEAD"))
}

func TestChatGraphGitCommitMatches(t *testing.T) {
	repo, base := graphTestRepo(t)
	branch := func(contents, message string) string {
		runGit(t, repo, "reset", "-q", "--hard", base)
		return graphTestCommit(t, repo, contents, message)
	}
	const change = "first distinctive line\nsecond distinctive line\n"
	source := branch(change, "change")
	copy := branch(change, "other version")
	unrelated := branch("unrelated\n", "change")
	target := branch(change, "landing\n\nUpstream-Commit: "+source)
	check := func(tip string, sources []string, want map[string]graphLanding) {
		t.Helper()
		r := graphRepo{dir: repo}
		got, err := r.landings(t.Context(), tip, sources)
		if err != nil || !maps.Equal(got, want) {
			t.Fatalf("landings = %v, %v, want %v", got, err, want)
		}
	}
	check(target, []string{base, source, copy, unrelated}, map[string]graphLanding{
		base: {base, "ancestor"}, source: {target, "sourced"}, copy: {target, "equivalent"},
	})
	revised := branch("different\n", "landing\n\nUpstream-Commit: "+source)
	check(revised, []string{source}, map[string]graphLanding{source: {revised, "sourced"}})
	larger := branch(change+"extra\n", "squashed")
	check(larger, []string{source}, map[string]graphLanding{source: {larger, "absorbed"}})
	check(unrelated, []string{source}, nil)
}
