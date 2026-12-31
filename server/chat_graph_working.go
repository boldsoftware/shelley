package server

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"shelley.exe.dev/db/generated"
)

type graphComparison struct {
	OID     string `json:"oid"`
	Added   int    `json:"added"`
	Removed int    `json:"removed"`
	File    string `json:"file,omitempty"`
}

type graphWorking struct {
	Comparison *graphComparison `json:"comparison,omitempty"`

	WorkspaceOnly bool         `json:"workspaceOnly,omitempty"`
	HistoryNotice string       `json:"historyNotice,omitempty"`
	Amendments    []graphDrawn `json:"amendments,omitempty"`
	SamePatch     bool         `json:"samePatch,omitempty"`
	Rebased       bool         `json:"rebased,omitempty"`
	GraphRoot     string       `json:"graphRoot,omitempty"`
	Anchor        string       `json:"anchor,omitempty"`

	Worktree    bool   `json:"worktree,omitempty"`
	GitRoot     string `json:"gitRoot"`
	Branch      string `json:"branch"`
	Head        string `json:"head"`
	Files       int    `json:"files"`
	AtRef       string `json:"atRef,omitempty"`
	TipAncestor string `json:"tipAncestor,omitempty"`
	TipGap      int    `json:"tipGap,omitempty"`
	Subject     string `json:"subject,omitempty"`
}

// This is checkout state, not evidence that the chat authored each edit.
func (s *Server) graphWorkingTrees(ctx context.Context, chat string, graphs []graphDrawing) ([]graphWorking, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var cwd string
	var paths []string
	err := s.db.Queries(ctx, func(q *generated.Queries) error {
		conv, err := q.GetConversation(ctx, chat)
		if err != nil {
			return err
		}
		if conv.Cwd != nil {
			cwd = *conv.Cwd
		}
		paths, err = q.RecentCheckouts(ctx, generated.RecentCheckoutsParams{Chat: chat})
		return err
	})
	if err != nil {
		s.logger.Warn("read chat checkouts", "error", err)
		return nil, err
	}
	active := len(paths)
	if _, err := s.db.GetConversationVM(ctx, chat); errors.Is(err, sql.ErrNoRows) && filepath.IsAbs(cwd) {
		if root, err := graphGit(ctx, cwd, "rev-parse", "--show-toplevel"); err == nil {
			paths = includeWorkspace(paths, root)
		}
	}
	var trees []graphWorking
	var common string
	var tipPatch func() (string, map[string]numstat)
	for i, root := range paths {
		if i == active && len(trees) > 0 {
			break
		}
		if ctx.Err() != nil || !filepath.IsAbs(root) {
			continue
		}
		info, err := graphGit(ctx, root, "rev-parse", "--show-prefix", "--path-format=absolute", "--git-dir", "--git-common-dir")
		dirs := strings.Split(info, "\n")
		if err != nil || len(dirs) != 3 || dirs[0] != "" {
			continue
		}
		status, err := graphGit(ctx, root, "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all")
		if err != nil {
			continue
		}
		tree := graphWorking{WorkspaceOnly: i == active, GitRoot: root, Worktree: dirs[1] != dirs[2]}
		// Without -z Git quotes newlines and emits one row per file, even for renames.
		for item := range strings.SplitSeq(status, "\n") {
			if oid, ok := strings.CutPrefix(item, "# branch.oid "); ok && validCommitHash(oid) {
				tree.Head = oid
			} else if branch, ok := strings.CutPrefix(item, "# branch.head "); ok {
				tree.Branch = branch
			} else if item != "" && item[0] != '#' {
				tree.Files++
			}
		}
		if len(graphs) > 0 && tree.Head != "" {
			tree.linkBranch(ctx, dirs[2], graphs, len(trees) == 0)
		}
		if len(trees) > 0 && len(graphs) > 0 && tree.Files == 0 && tree.Anchor == "" && tree.HistoryNotice == "" {
			continue
		}
		if tree.Head != "" && (tree.Anchor == "" || tree.SamePatch || tree.TipAncestor != "") {
			target, err := readGraphTarget(ctx, root)
			if err == nil && target.oid == tree.Head {
				tree.AtRef = target.ref
			}
			if subject, err := graphGit(ctx, root, "show", "-s", "--format=%s", tree.Head); err == nil && !graphPrivateText(subject) {
				tree.Subject = subject
			}
		}
		if len(trees) == 0 && tree.Anchor != "" && tree.TipAncestor == "" {
			common = dirs[2]
			tipPatch = sync.OnceValues(func() (string, map[string]numstat) {
				return graphComparisonStats(ctx, root, "show", "--format=%P", tree.Head)
			})
		} else if tipPatch != nil && dirs[2] == common && tree.Files > 0 && tree.Files <= 32 {
			parent, patch := tipPatch()
			if tree.Head != "" && tree.Head == parent && tree.Files == len(patch) {
				tree.Comparison = tree.compareTip(ctx, status, trees[0].Head, patch)
			}
		}
		trees = append(trees, tree)
	}
	return trees, ctx.Err()
}

// Only compare ordinary tracked edits covering exactly the tip's paths.
func (tree graphWorking) compareTip(ctx context.Context, status, oid string, patch map[string]numstat) *graphComparison {
	// Zero counts also represent binary files and mode changes.
	for row := range strings.SplitSeq(status, "\n") {
		if strings.HasPrefix(row, "#") {
			continue
		}
		f := strings.SplitN(row, " ", 9)
		if len(f) != 9 || f[0] != "1" || f[2] != "N..." || patch[f[8]] == (numstat{}) {
			return nil
		}
	}
	_, delta := graphComparisonStats(ctx, tree.GitRoot, "diff", oid)
	if delta == nil || len(delta) >= len(patch) {
		return nil
	}
	result := &graphComparison{OID: oid}
	for file, n := range delta {
		if patch[file] == (numstat{}) || n == (numstat{}) {
			return nil
		}
		result.Added += n.additions
		result.Removed += n.deletions
		if len(delta) == 1 && !graphPrivateText(file) {
			result.File = file
		}
	}
	return result
}

func graphComparisonStats(ctx context.Context, root string, args ...string) (string, map[string]numstat) {
	flags := []string{"-c", "core.bigFileThreshold=1m", args[0], "--no-ext-diff", "--no-textconv", "--no-renames", "--numstat", "-z"}
	cmd := graphGitCommand(ctx, root, append(flags, args[1:]...)...)
	out := cappedBuffer{max: 64 << 10}
	cmd.Stdout = &out
	if cmd.Run() != nil || out.over {
		return "", nil
	}
	raw, parent := out.buf.String(), ""
	if args[0] == "show" {
		parent, raw, _ = strings.Cut(raw, "\x00")
		raw = strings.TrimPrefix(raw, "\n")
	}
	files, err := parseNumstatZ(raw)
	if err != nil {
		return "", nil
	}
	return parent, files
}

// Keep live branch history separate from the commits attributed to the chat.
func (tree *graphWorking) linkBranch(ctx context.Context, common string, graphs []graphDrawing, latest bool) {
	for _, g := range graphs {
		tips := make(map[string]bool)
		seen := make(map[string]bool)
		work := make(map[string]bool)
		for _, c := range g.Commits {
			seen[c.OID] = true
			work[c.OID] = !c.Base
			if !c.Base && c.Branch == tree.Branch {
				tips[c.OID] = true
			}
		}
		if !latest && len(tips) == 0 {
			continue
		}
		if g.GitRoot != tree.GitRoot {
			dir, err := graphGit(ctx, g.GitRoot, "rev-parse", "--path-format=absolute", "--git-common-dir")
			if err != nil || dir != common {
				continue
			}
		}
		// The checkout still belongs to this repository after a rewrite.
		// Only actual ancestry gets a solid line to a chat commit.
		tree.GraphRoot = g.GitRoot
		if tips[tree.Head] || (latest && work[tree.Head]) {
			tree.Anchor = tree.Head
			return
		}
		if latest && tree.Branch == "(detached)" {
			if from := tree.detachedSource(ctx, work); from != "" {
				tree.Anchor, tree.SamePatch = from, true
				return
			}
		}
		log, err := graphGit(ctx, tree.GitRoot, "rev-list", "--first-parent", "-64", tree.Head)
		if err != nil {
			tree.HistoryNotice = "Couldn’t read branch history."
			return
		}
		depths := make(map[string]int)
		for depth, oid := range strings.Split(log, "\n") {
			if tips[oid] || latest && work[oid] {
				if depth > 0 {
					tree.TipAncestor, tree.TipGap = oid, depth-1
				}
				if !tips[oid] {
					return
				}
				tree.Anchor = oid
				break
			}
			depths[oid] = depth
		}
		if len(tips) == 0 || tree.Branch == "(detached)" {
			return
		}
		history, err := graphGit(ctx, tree.GitRoot, "reflog", "show", "-65", "--format=%H%x00%P%x00%gs%x00%s", "refs/heads/"+tree.Branch)
		if err != nil || !strings.HasPrefix(history, tree.Head+"\x00") {
			tree.HistoryNotice = "Branch history unavailable. Couldn’t verify amendments."
			return
		}
		// Follow ordinary commits by first parent. Amends keep the same
		// parents. Cross a rebase only if Git replayed the same patch.
		var drafts []graphDrawn
		var parents string
		expected := tree.Head
		rebased := false
		for i, line := range strings.Split(history, "\n") {
			if i == 64 {
				tree.HistoryNotice = "Only the last 64 branch updates were checked."
				return
			}
			fields := strings.Split(line, "\x00")
			if len(fields) != 4 {
				tree.HistoryNotice = "Branch history is incomplete."
				return
			}
			oid, action := fields[0], fields[2]
			if len(drafts) > 0 {
				last := &drafts[len(drafts)-1]
				if last.Rewrite != nil {
					if validCommitHash(fields[1]) && tree.samePatch(ctx, oid, last.OID) {
						last.Rewrite.From = oid
						parents = fields[1]
					} else {
						expected, drafts = "", nil
					}
				} else if fields[1] != parents {
					tree.HistoryNotice = "Amendment history is incomplete."
					return
				}
			}
			if tips[oid] {
				tree.Rebased = rebased && tree.Anchor == "" && len(drafts) == 0
				if len(drafts) > 0 {
					if err := addGraphSizes(ctx, tree.GitRoot, drafts, nil); err != nil {
						tree.HistoryNotice = "Couldn’t read earlier amendments."
						return
					}
					tree.Anchor, tree.Amendments = oid, drafts
					tree.TipAncestor, tree.TipGap = "", 0
					if n := depths[drafts[0].OID]; n > 0 {
						tree.TipAncestor, tree.TipGap = drafts[0].OID, n-1
					}
				}
				return
			}
			if strings.HasPrefix(action, "rebase (finish):") {
				rebased = rebased || !slices.ContainsFunc(g.Commits, func(c graphDrawn) bool {
					return c.Branch == tree.Branch && c.RebasedOnto == oid
				})
			}
			if len(drafts) == 0 {
				if _, ok := depths[oid]; !ok || oid != expected {
					expected = ""
					continue
				}
				parents = fields[1]
			}
			replay := validCommitHash(parents) && action == "rebase (finish): refs/heads/"+tree.Branch+" onto "+parents
			switch {
			case strings.HasPrefix(action, "commit:"):
				expected, _, _ = strings.Cut(parents, " ")
				drafts = nil
			case (replay || strings.HasPrefix(action, "commit (amend):")) && !seen[oid] && !graphPrivateText(fields[3]):
				seen[oid] = true
				draft := graphDrawn{OID: oid, Subject: fields[3], Branch: tree.Branch}
				if replay {
					draft.Rewrite = &graphRewrite{Onto: parents}
				}
				drafts = append(drafts, draft)
			default:
				expected, drafts = "", nil
			}
		}
		if len(drafts) > 0 {
			tree.HistoryNotice = "Amendment history is incomplete."
		}
		return
	}
}

// A detached rebase leaves picks in this worktree's HEAD reflog. Only
// compare the tip with the checkout immediately before that rebase.
func (tree *graphWorking) detachedSource(ctx context.Context, work map[string]bool) string {
	log, err := graphGit(ctx, tree.GitRoot, "reflog", "show", "-65", "--format=%H%x00%gs", "HEAD")
	if err != nil || !strings.HasPrefix(log, tree.Head+"\x00") {
		return ""
	}
	lines := strings.Split(log, "\n")
	for i, line := range lines {
		_, action, _ := strings.Cut(line, "\x00")
		if strings.HasPrefix(action, "rebase (pick):") {
			continue
		}
		if i == 0 || i+1 == len(lines) || !strings.HasPrefix(action, "rebase (start):") {
			break
		}
		from, _, _ := strings.Cut(lines[i+1], "\x00")
		if work[from] && tree.samePatch(ctx, from, tree.Head) {
			return from
		}
		break
	}
	return ""
}

func (tree *graphWorking) samePatch(ctx context.Context, from, to string) bool {
	patches, partial, err := graphPatchesBounded(ctx, tree.GitRoot, from, to)
	p, q := patches[from], patches[to]
	return err == nil && !partial && p != nil && q != nil && !p.unsupported && !q.unsupported && p.id != "" && p.id == q.id
}
