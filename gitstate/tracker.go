package gitstate

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Tracker detects new commits in a conversation's repositories: the
// one holding its working directory, and those its commands ran git in,
// which the working directory need not contain.
type Tracker struct {
	cwd func() string

	mu sync.Mutex
	// holds maps each watched directory, one git ran in or the repository
	// holding it, to the number of running commands that touched it. It is
	// watched until the first check after that is zero.
	holds map[string]int
	// states maps each watched worktree to its last observed state.
	states map[string]*GitState
}

// NewTracker returns a Tracker for the working directory that cwd returns.
func NewTracker(cwd func() string) *Tracker {
	t := &Tracker{cwd: cwd, holds: map[string]int{}, states: map[string]*GitState{}}
	if state := stateOf(cwd()); state.IsRepo {
		t.states[state.Worktree] = state
	}
	return t
}

// stateOf returns the git state of dir, resolving symlinks so that each
// repository has one worktree path, spelled as git spells it.
func stateOf(dir string) *GitState {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return GetGitState(dir)
}

// Touch notes that a command that runs git in dir, which need not exist
// yet, is about to start. Call release once it exits.
func (t *Tracker) Touch(dir string) (release func()) {
	// Watch dir, which may become a repository, and the one holding it,
	// which outlives dir.
	dirs := []string{filepath.Clean(dir)}
	state := stateOf(dir)
	if state.IsRepo && state.Worktree != dirs[0] {
		dirs = append(dirs, state.Worktree)
	}
	cwd := stateOf(t.cwd())
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, watched := t.holds[state.Worktree]; state.IsRepo && !watched && (state.Worktree != cwd.Worktree || t.states[state.Worktree] == nil) {
		// Changes made since it was last watched are not the conversation's.
		t.states[state.Worktree] = state
	}
	for _, d := range dirs {
		t.holds[d]++
	}
	return sync.OnceFunc(func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		for _, d := range dirs {
			t.holds[d]--
		}
	})
}

// Changes separates newly committed tips from checkout-only changes.
func (t *Tracker) Changes() (commits, checkouts []*GitState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	report := func(state *GitState) {
		if !state.IsRepo {
			return
		}
		last := t.states[state.Worktree]
		t.states[state.Worktree] = state
		if last.Equal(state) {
			return
		}
		_, watched := t.holds[state.Worktree]
		// Without a baseline or a watch, we just moved into this checkout.
		if (last != nil || watched) && state.FullCommit != "" &&
			(last == nil || state.FullCommit != last.FullCommit) && headWasCommitted(state) {
			commits = append(commits, state)
		} else if state.FullCommit != "" {
			checkouts = append(checkouts, state)
		}
	}
	cwd := stateOf(t.cwd())
	report(cwd)
	keep := map[string]bool{cwd.Worktree: true}
	for _, dir := range slices.Sorted(maps.Keys(t.holds)) {
		// A missing directory would look up the repository around it.
		if _, err := os.Stat(dir); err == nil {
			state := stateOf(dir)
			report(state)
			if t.holds[dir] > 0 {
				keep[state.Worktree] = true
			}
		}
		if t.holds[dir] == 0 {
			delete(t.holds, dir)
		}
	}
	maps.DeleteFunc(t.states, func(path string, _ *GitState) bool { return !keep[path] })
	return commits, checkouts
}

func headWasCommitted(state *GitState) bool {
	out, err := exec.Command("git", "-C", state.Worktree, "reflog", "show", "-2", "--format=%H%x00%gs", "HEAD").Output()
	if err != nil {
		return false
	}
	top, prior, _ := strings.Cut(string(out), "\n")
	hash, action, _ := strings.Cut(top, "\x00")
	if hash != state.FullCommit {
		return false
	}
	verb, detail, _ := strings.Cut(action, ": ")
	if strings.HasSuffix(verb, " (finish)") {
		previousHash, previousAction, _ := strings.Cut(prior, "\x00")
		previousVerb, _, _ := strings.Cut(previousAction, ": ")
		// A fast-forward rebase has no pick at the new tip.
		return previousHash == hash && strings.HasSuffix(previousVerb, " (pick)")
	}
	return verb == "commit" || strings.HasPrefix(verb, "commit (") || (verb == "cherry-pick" && detail != "fast-forward") || verb == "revert" ||
		((strings.HasPrefix(verb, "merge ") || verb == "pull" || strings.HasPrefix(verb, "pull ")) &&
			strings.HasPrefix(detail, "Merge made by "))
}
