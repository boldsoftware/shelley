package claudetool

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

//go:embed checkout_snapshot.sh
var checkoutSnapshot string

type jobCheckout struct {
	root, commonDir, logPath, branch, commit, reflog string
	missing                                          string
}

type GitEvidence struct {
	Machine   string `json:"machine,omitempty"`
	Worktree  string `json:"worktree"`
	CommonDir string `json:"common_dir,omitempty"`

	Commits    []GitEvidenceCommit `json:"commits,omitempty"`
	Unresolved bool                `json:"unresolved,omitempty"`
}

type GitEvidenceCommit struct {
	Action  string `json:"action,omitempty"`
	OID     string `json:"oid"`
	Subject string `json:"subject"`
	Branch  string `json:"branch"`
}

func readCheckout(ctx context.Context, dir string) (jobCheckout, error) {
	cmd := exec.CommandContext(ctx, "bash", "-c", checkoutSnapshot, "shelley", dir)
	cmd.WaitDelay = 250 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return jobCheckout{}, err
	}
	fields := strings.SplitN(string(out), "\x00", 7)
	if len(fields) == 3 && fields[0] == "missing" && fields[1] != "" && fields[2] == "" {
		return jobCheckout{missing: fields[1]}, nil
	}
	if len(fields) != 7 || fields[0] != "checkout" || len(fields[6]) > 1<<20 {
		return jobCheckout{}, fmt.Errorf("invalid or oversized checkout snapshot for %s", dir)
	}
	return jobCheckout{
		root: fields[1], commonDir: fields[2], logPath: fields[3], branch: fields[4], commit: fields[5], reflog: fields[6],
	}, nil
}

// Mark both jobs when a directory or its worktree overlaps. Removing
// an observation from the active set freezes its overlap flags.
type checkoutObservation map[string]bool

var (
	checkoutMu      sync.Mutex
	activeCheckouts = map[*checkoutObservation]bool{}
)

func (o *checkoutObservation) touch(paths ...string) {
	checkoutMu.Lock()
	defer checkoutMu.Unlock()
	activeCheckouts[o] = true
	for _, path := range paths {
		if _, known := (*o)[path]; path == "" || known {
			continue
		}
		(*o)[path] = false
		for other := range activeCheckouts {
			if _, ok := (*other)[path]; other != o && ok {
				(*o)[path], (*other)[path] = true, true
			}
		}
	}
}

// observeJob records append-only HEAD reflog deltas for local Git commands.
// Call the returned function once, even when the command failed to start.
func observeJob(ctx context.Context, dirs []string) func(bool) []GitEvidence {
	observation := make(checkoutObservation)
	observation.touch(dirs...)
	snapshot := func(ctx context.Context) []jobCheckout {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		checkouts := make([]jobCheckout, len(dirs))
		for i, dir := range dirs {
			snap, err := readCheckout(ctx, dir)
			if err != nil {
				slog.DebugContext(ctx, "capture git state", "error", err)
				continue
			}
			checkouts[i] = snap
			observation.touch(snap.root, snap.missing)
		}
		return checkouts
	}
	before := snapshot(ctx)
	return func(started bool) []GitEvidence {
		var after []jobCheckout
		if started {
			after = snapshot(context.WithoutCancel(ctx))
		}
		checkoutMu.Lock()
		delete(activeCheckouts, &observation)
		checkoutMu.Unlock()
		if !started {
			return nil
		}
		var out []GitEvidence
		seen := make(map[string]bool)
		for i, dir := range dirs {
			prev, next := before[i], after[i]
			root := cmp.Or(next.root, dir)
			if seen[root] {
				continue
			}
			seen[root] = true
			item := GitEvidence{Worktree: root, CommonDir: cmp.Or(next.commonDir, prev.commonDir)}
			if observation[dir] || observation[root] || observation[prev.missing] {
				item.Unresolved = true
			} else {
				item.Commits, item.Unresolved = commitDelta(prev, next)
			}
			out = append(out, item)
		}
		return out
	}
}

func commitDelta(prev, next jobCheckout) ([]GitEvidenceCommit, bool) {
	if next.root == "" {
		return nil, next.missing == "" || prev.missing != next.missing
	}
	if prev.root == next.root && prev.logPath == next.logPath && prev.commonDir == next.commonDir {
		if !strings.HasPrefix(next.reflog, prev.reflog) || (prev.reflog == "" && prev.commit != "") {
			return nil, true
		}
	} else if prev.missing != next.root {
		// Only a directory known to be absent may start from an empty baseline.
		return nil, true
	}
	delta := strings.TrimPrefix(next.reflog, prev.reflog)
	if delta == "" {
		return nil, prev.commit != next.commit
	}
	if !strings.HasSuffix(delta, "\n") || (prev.reflog != "" && !strings.HasSuffix(prev.reflog, "\n")) {
		return nil, true
	}
	lines := strings.Split(strings.TrimSuffix(delta, "\n"), "\n")
	var commits []GitEvidenceCommit
	branch, tip := next.branch, next.commit
	for _, line := range slices.Backward(lines) {
		meta, msg, _ := strings.Cut(line, "\t")
		fields := strings.SplitN(meta, " ", 3)
		if len(fields) != 3 || tip == "" || fields[1] != tip {
			return nil, true
		}
		old, oid := fields[0], fields[1]
		action, subject, _ := strings.Cut(msg, ":")
		subject = strings.TrimSpace(subject)
		tip = old
		if action == "rebase (finish)" {
			branch = ""
			if name, ok := strings.CutPrefix(subject, "returning to refs/heads/"); ok {
				branch = name
			}
			continue
		}
		if strings.HasPrefix(action, "merge ") && strings.HasPrefix(subject, "Merge made by ") {
			action, subject = "commit (merge)", ""
		}
		label := ""
		switch action {
		case "commit", "commit (initial)":
		case "commit (amend)":
			label = "Amended"
		case "commit (merge)":
			label = "Merged"
		case "cherry-pick", "commit (cherry-pick)":
			if subject == "fast-forward" {
				continue
			}
			label = "Cherry-picked"
		case "revert":
			label = "Reverted"
		case "rebase (pick)", "rebase (reword)", "rebase (squash)", "rebase (fixup)", "rebase (continue)":
			label = "Rebased"
		default:
			branch = ""
			continue
		}
		if old != oid {
			commits = append(commits, GitEvidenceCommit{OID: oid, Subject: subject, Branch: branch, Action: label})
		}
	}
	if prev.commit != "" && tip != prev.commit {
		return nil, true
	}
	slices.Reverse(commits)
	return commits, false
}
