package server

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
)

type graphLanding struct{ OID, Kind string }

var errGraphMatchPartial = errors.New("git graph matching partial")

func graphIsAncestor(ctx context.Context, dir, ancestor, tip string) (bool, error) {
	_, err := graphGit(ctx, dir, "merge-base", "--is-ancestor", ancestor, tip)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return err == nil, err
}

// Compare changes to individual commits, not to the current upstream tree.
// The latter could contain the code but says nothing about where it landed.
func (r *graphRepo) landings(ctx context.Context, target string, oids []string) (map[string]graphLanding, error) {
	found := map[string]graphLanding{}
	if target == "" {
		return found, nil
	}
	// A single revision walk finds all chat commits outside the target.
	// For a long divergence, verify IDs beyond the cutoff individually.
	out, err := graphGit(ctx, r.dir, append([]string{"rev-list", "-20000", "^" + target}, oids...)...)
	if err != nil {
		return found, err
	}
	outside := map[string]bool{}
	for oid := range strings.SplitSeq(out, "\n") {
		outside[oid] = true
	}
	var pending []string
	for _, oid := range oids {
		ancestor := !outside[oid]
		if ancestor && len(outside) == 20000 {
			ancestor, err = graphIsAncestor(ctx, r.dir, oid, target)
			if err != nil {
				return found, err
			}
		}
		if ancestor {
			found[oid] = graphLanding{oid, "ancestor"}
		} else {
			pending = append(pending, oid)
		}
	}
	if len(pending) == 0 {
		return found, nil
	}
	base, err := graphGit(ctx, r.dir, append([]string{"merge-base", "--octopus", target}, pending...)...)
	if err != nil {
		return found, err
	}
	// Read explicit credits and changed paths in the same history walk.
	const format = "--format=%x00%H%x00%(trailers:key=Upstream-Commit,valueonly,unfold)%x00"
	log, err := graphGit(ctx, r.dir, "log", "--no-merges", "--no-renames", "--name-only", format, "-n", "2049", base+".."+target)
	if err != nil {
		return found, err
	}
	records := strings.Split(log, "\x00")[1:]
	if len(records)%3 != 0 {
		return found, errGraphMatchPartial
	}
	partial := len(records) > 2048*3
	credits := map[string]string{}
	for entry := range slices.Chunk(records, 3) {
		for line := range strings.SplitSeq(entry[1], "\n") {
			value := strings.TrimSpace(line)
			if value == "" {
				continue
			}
			if old, ok := credits[value]; ok && old != entry[0] {
				credits[value] = "" // conflicting credits
			} else {
				credits[value] = entry[0]
			}
		}
	}
	pending = slices.DeleteFunc(pending, func(oid string) bool {
		landing, ok := credits[oid]
		if landing != "" {
			found[oid] = graphLanding{landing, "sourced"}
		} else if ok {
			partial = true
		}
		return landing != ""
	})
	if len(pending) > 0 {
		err = r.matchPatches(ctx, pending, records, found)
	}
	if partial && err == nil {
		err = errGraphMatchPartial
	}
	return found, err
}

// Only expand commits touching a file this chat changed. Patch comparison
// still needs the whole change, including files outside the intersection.
func (r *graphRepo) matchPatches(ctx context.Context, pending, records []string, found map[string]graphLanding) error {
	files, err := graphGit(ctx, r.dir, append([]string{"log", "--no-walk", "--format=", "--name-only", "--no-renames"}, pending...)...)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for f := range strings.SplitSeq(files, "\n") {
		wanted[f] = f != ""
	}
	var candidates []string
	for entry := range slices.Chunk(records, 3) {
		for path := range strings.SplitSeq(entry[2], "\n") {
			if wanted[path] {
				candidates = append(candidates, entry[0])
				break
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	var srcPartial bool
	r.patches, srcPartial, err = graphPatchesBounded(ctx, r.dir, pending...)
	if err != nil {
		return err
	}
	dst, dstPartial, err := graphPatchesBounded(ctx, r.dir, candidates...)
	if err != nil {
		return err
	}
	var matchErr error
	for oid, p := range r.patches {
		var equivalents, absorbed []string
		for candidate, q := range dst {
			equal := p.id != "" && p.id == q.id
			if !equal && !q.includes(p) {
				continue
			}
			// A reapplication after a revert isn't a landing in its own past.
			ancestor, err := graphIsAncestor(ctx, r.dir, candidate, oid)
			if err != nil {
				return err
			}
			if ancestor {
				continue
			}
			if equal {
				equivalents = append(equivalents, candidate)
			} else {
				absorbed = append(absorbed, candidate)
			}
		}
		if len(equivalents) == 1 {
			found[oid] = graphLanding{equivalents[0], "equivalent"}
		} else if len(equivalents) == 0 && len(absorbed) == 1 {
			found[oid] = graphLanding{absorbed[0], "absorbed"}
		} else if len(equivalents) > 1 || len(absorbed) > 1 {
			matchErr = errors.New("multiple upstream commits match a change")
		}
	}
	// Keep the already compared landing patches for the conversation graph.
	for _, m := range found {
		if p := dst[m.OID]; p != nil && r.patches != nil {
			r.patches[m.OID] = p
		}
	}
	if (srcPartial || dstPartial) && matchErr == nil {
		return errGraphMatchPartial
	}
	return matchErr
}

type graphPatch struct {
	id          string
	lines       map[string]int
	distinctive int
	unsupported bool
}

func (p *graphPatch) includes(other *graphPatch) bool {
	if other.unsupported || other.distinctive < 2 || len(other.lines) >= len(p.lines) {
		return false
	}
	for line, count := range other.lines {
		if p.lines[line] < count {
			return false
		}
	}
	return true
}

func graphPatchesBounded(ctx context.Context, dir string, revs ...string) (map[string]*graphPatch, bool, error) {
	// Let Git represent large generated blobs by object ID. Their contents
	// must not crowd all the other files out of the comparison window.
	args := []string{"-c", "core.bigFileThreshold=1m", "log", "--no-walk", "--full-index", "--no-merges", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--no-notes", "--format=commit %H", "-p"}
	cmd := graphGitCommand(ctx, dir, append(args, revs...)...)
	out := cappedBuffer{max: 16 << 20}
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, false, err
	}
	raw := out.buf.String()
	if out.over {
		last := strings.LastIndex(raw, "\ncommit ")
		if last == -1 {
			return nil, true, nil
		}
		raw = raw[:last+1]
	}
	patches := map[string]*graphPatch{}
	var cur *graphPatch
	var file string
	inHunk := false
	for line := range strings.SplitSeq(raw, "\n") {
		if oid, ok := strings.CutPrefix(line, "commit "); ok {
			cur = &graphPatch{lines: map[string]int{}}
			patches[oid] = cur
			inHunk = false
		} else if cur != nil {
			switch {
			case strings.HasPrefix(line, "diff --git "):
				file, inHunk = line, false
			case strings.HasPrefix(line, "@@ "):
				inHunk = true
			case inHunk && len(line) > 1 && (line[0] == '+' || line[0] == '-'):
				key := file + "\x00" + line
				cur.lines[key]++
				if line[0] == '+' && len(strings.TrimSpace(line[1:])) >= 16 && cur.lines[key] == 1 {
					cur.distinctive++
				}
			case !inHunk && (strings.HasPrefix(line, "Binary files ") || strings.HasPrefix(line, "old mode ")):
				cur.unsupported = true
			}
		}
	}

	ids := graphGitCommand(ctx, dir, "patch-id", "--stable")
	ids.Stdin = strings.NewReader(raw)
	result, err := ids.Output()
	if err != nil {
		return nil, false, err
	}
	for line := range strings.SplitSeq(string(result), "\n") {
		id, oid, ok := strings.Cut(line, " ")
		if ok && patches[oid] != nil {
			patches[oid].id = id
		}
	}
	return patches, out.over, nil
}
