package server

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"shelley.exe.dev/db/generated"
)

type graphCheck struct {
	Note      string `json:"note,omitempty"`
	Earlier   bool   `json:"earlier,omitempty"`
	Name      string `json:"name"`
	Passed    bool   `json:"passed"`
	ID        string `json:"id,omitempty"`
	ToolUseID string `json:"toolUseId,omitempty"`
}

type graphRun struct {
	start, end, when int64
	dir, command     string
	check            graphCheck
	beforeCommit     bool
}

type graphPush struct {
	oid    string
	action graphAction
}

type graphCall struct {
	raw, cmd string
	dynamic  bool
	goTest   bool
	pkg      string
}

// Only simple commands and && chains give us a reliable execution order.
func graphChain(file *syntax.File, command string) []graphCall {
	if len(file.Stmts) != 1 {
		return nil
	}
	var calls []graphCall
	var visit func(*syntax.Stmt) bool
	visit = func(s *syntax.Stmt) bool {
		if s.Negated || s.Background || s.Coprocess {
			return false
		}
		if b, ok := s.Cmd.(*syntax.BinaryCmd); ok {
			return b.Op == syntax.AndStmt && visit(b.X) && visit(b.Y)
		}
		c, ok := s.Cmd.(*syntax.CallExpr)
		if !ok || len(c.Args) == 0 {
			return false
		}
		call := graphCall{raw: command[c.Pos().Offset():c.End().Offset()], cmd: command[c.Args[0].Pos().Offset():c.End().Offset()]}
		syntax.Walk(c, func(n syntax.Node) bool {
			switch n.(type) {
			case *syntax.ParamExp, *syntax.CmdSubst, *syntax.ArithmExp, *syntax.ProcSubst:
				call.dynamic = true
			}
			return !call.dynamic
		})
		call.goTest = len(c.Args) >= 2 && c.Args[0].Lit() == "go" && c.Args[1].Lit() == "test"
		if call.goTest {
			for _, arg := range c.Args[2:] {
				if pkg, ok := strings.CutPrefix(arg.Lit(), "./"); ok {
					if call.pkg != "" || strings.Contains(pkg, "...") {
						call.pkg = ""
						break
					}
					call.pkg = strings.TrimRight(pkg, "/")
				}
			}
		}
		calls = append(calls, call)
		return true
	}
	if !visit(file.Stmts[0]) {
		return nil
	}
	return calls
}

var (
	graphRunCandidate = regexp.MustCompile(`test|type-check|lint|build|push`)
	graphTask         = regexp.MustCompile(`^(?:(?:\./)?scripts/with-node )?pnpm (?:--dir[ =](\S+) )?(?:run )?(type-check(?::vue)?|lint|test)(?:\s|$)`)
	graphTasks        = map[string]string{"type-check": "Type checks", "type-check:vue": "Type checks", "lint": "Lint", "test": "UI tests"}
	graphGoPass       = regexp.MustCompile(`(?m)^ok[ \t]+\S+[ \t]+.*$`)
	graphSetupFailed  = regexp.MustCompile(`(?m)^(?:.*: )?cd: `)
	graphCheckOutput  = regexp.MustCompile(`(?im)^(?:\$ |.*error TS[0-9]+|.*ELIFECYCLE|.*error.*eslint|make(?:\[\d+\])?: |npm (?:err|error)|.*ERR_PNPM_|not ok )`)
)

// Split a chain only when a package report identifies one command.
// An unmatched failure belongs to the script, never to a guessed package.
func graphGoReports(calls []graphCall, output string) (map[string]string, bool) {
	var packages []string
	for _, call := range calls {
		if call.goTest {
			packages = append(packages, call.pkg)
		}
	}
	if len(packages) < 2 {
		return nil, false
	}
	reports := make(map[string]string)
	unclaimed := graphGoFail.MatchString(output)
	if slices.Contains(packages, "") {
		return reports, unclaimed
	}
lines:
	for line := range strings.SplitSeq(output, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || (f[0] != "ok" && f[0] != "FAIL" && f[0] != "?") {
			continue
		}
		owner := ""
		for _, pkg := range packages {
			if f[1] == pkg || strings.HasSuffix(f[1], "/"+pkg) {
				if owner != "" {
					continue lines
				}
				owner = pkg
			}
		}
		if owner != "" && !graphGoFail.MatchString(reports[owner]) {
			reports[owner] = line
			if f[0] == "FAIL" {
				unclaimed = false
			}
		}
	}
	return reports, unclaimed
}

func graphGoPassed(output string) bool {
	for _, line := range graphGoPass.FindAllString(output, -1) {
		if !strings.Contains(line, "[no tests to run]") && !strings.Contains(line, "[no test files]") {
			return true
		}
	}
	return false
}

var (
	graphCompileOnly = regexp.MustCompile(`(?:^| )-run[ =](?:'\^\$'|"\^\$"|\^\$)(?: |$)`)
	graphGoFail      = regexp.MustCompile(`(?m)^(?:--- )?FAIL\b`)
	graphCD          = regexp.MustCompile(`^cd[ \t]+(~(?:/[./\w-]*)?|[./\w-]+)$`)
	graphPushTo      = regexp.MustCompile(`^git (?:-C \S+ )*push (?:(?:--force-with-lease(?:=\S+)?|--force|-f|-u|--set-upstream|--atomic) )*([\w][\w.-]*)(?:\s|$)`)
)

var graphMakeFail = regexp.MustCompile(`(?m)^make(?:\[\d+\])?: \*\*\*`)

func (h *graphHistory) recordRun(row generated.Message, start int64, toolID, dir, command, output string, success bool) {
	if !graphRunCandidate.MatchString(command) {
		return
	}
	if !filepath.IsAbs(dir) {
		dir = ""
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return
	}
	retryCommand := command
	add := func(name, cwd, note string, passed, before bool) {
		check := graphCheck{Name: name, Note: note, Passed: passed && note == "", ID: row.MessageID, ToolUseID: toolID}
		h.runs = append(h.runs, graphRun{start, row.SequenceID, row.CreatedAt.Unix(), cwd, retryCommand, check, before})
	}
	calls := graphChain(file, command)
	if len(calls) == 0 {
		// A script's exit status may belong to a different command.
		tests, build := graphGoFail.MatchString(output), graphMakeFail.MatchString(output)
		syntax.Walk(file, func(n syntax.Node) bool {
			if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) >= 2 {
				switch {
				case tests && c.Args[0].Lit() == "go" && c.Args[1].Lit() == "test":
					add("Go tests", "", "", false, false)
					tests = false
				case build && c.Args[0].Lit() == "make" && c.Args[1].Lit() == "build":
					add("Build", "", "", false, false)
					build = false
				}
			}
			return tests || build
		})
		return
	}

	afterCD := len(calls) == 2 && graphCD.MatchString(calls[0].cmd)
	reports, scriptFailure := graphGoReports(calls, output)
	if scriptFailure {
		add("Go tests", "", "", false, false)
	}
	sawGit := false
	for i, call := range calls {
		cmd := call.cmd
		if strings.HasPrefix(cmd, "git ") {
			sawGit = true
			if success && strings.Count(command, "push ") == 1 && strings.Contains(output, "To ") {
				h.recordPush(row.MessageID, toolID, cmd, output)
			}
			continue
		}
		cwd, name, note := dir, "", ""
		report, passed := output, success
		switch {
		case strings.HasPrefix(cmd, "cd "), strings.HasPrefix(cmd, "cd\t"), cmd == "cd":
			m := graphCD.FindStringSubmatch(cmd)
			if m == nil || strings.HasPrefix(m[1], "-") {
				dir = ""
			} else if strings.HasPrefix(m[1], "~") {
				dir = ""
				if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
					dir = filepath.Join(home, m[1][1:])
				}
			} else if filepath.IsAbs(m[1]) {
				dir = filepath.Clean(m[1])
			} else if dir != "" {
				dir = filepath.Join(dir, m[1])
			}
			continue
		case strings.HasPrefix(cmd, "pushd"), strings.HasPrefix(cmd, "popd"):
			dir = ""
			continue
		case call.goTest:
			if scriptFailure {
				continue
			}
			if reports != nil {
				report = reports[call.pkg]
				passed = graphGoPass.MatchString(report)
			}
			name = "Go tests"
			if graphCompileOnly.MatchString(cmd) {
				name = "Go compile"
			} else if strings.Contains(call.raw, "LAZYCUE_INTEGRATION=1") && call.pkg == "test" {
				name = "LazyCUE"
			}
			if passed && name != "Go compile" && !graphGoPassed(report) {
				note = "inconclusive"
				if strings.Contains(report, "[no tests to run]") || strings.Contains(report, "[no test files]") {
					note = "no tests ran"
				}
			}
		case cmd == "make build":
			name = "Build"
		case cmd == "node --test" || strings.HasPrefix(cmd, "node --test "):
			name = "UI tests"
		default:
			task := graphTask.FindStringSubmatch(cmd)
			if task == nil {
				continue
			}
			if task[1] != "" && (!filepath.IsLocal(task[1]) || strings.ContainsAny(task[1], `'"~\`)) {
				cwd = ""
			}
			name = graphTasks[task[2]]
		}
		// Keep an ambiguous rerun from leaving a stale pass as the latest result.
		if !passed && len(calls) > 1 {
			switch {
			case call.goTest && graphGoFail.MatchString(report):
			case afterCD && graphSetupFailed.MatchString(output):
				note = "cd failed"
			case afterCD && graphCheckOutput.MatchString(output):
			default:
				note = "inconclusive"
			}
		}
		if call.dynamic || strings.Contains(command, " -C") || strings.Contains(command, " --cwd") {
			cwd = ""
		}
		before := success && toolID != "" && !sawGit && i == len(calls)-2 &&
			strings.HasPrefix(calls[i+1].cmd+" ", "git commit ")
		retryCommand = command
		if afterCD || reports != nil && call.goTest {
			retryCommand = call.raw
		}
		add(name, cwd, note, passed, before)
	}
}

func (h *graphHistory) recordPush(message, tool, cmd, output string) {
	remote := graphPushTo.FindStringSubmatch(cmd)
	if remote == nil || strings.Contains(cmd, "--dry-run") || slices.Contains(strings.Fields(cmd), "-n") {
		return
	}
	for _, m := range graphPushUpdate.FindAllStringSubmatch(output, -1) {
		label := "Pushed to "
		if strings.HasPrefix(m[0], " + ") {
			label = "Force-pushed to "
		}
		action := graphAction{ID: message, ToolUseID: tool, Label: label + remote[1] + "/" + m[2]}
		h.pushes = append(h.pushes, graphPush{m[1], action})
	}
}

func (h *graphHistory) attachRuns(chat string, data *chatGraph) {
	for _, push := range h.pushes {
		if c := data.uniqueCommit(push.oid); c != nil {
			c.Actions = append(c.Actions, push.action)
		}
	}
	// A slow rerun may finish after its replacement. Keep the completion as the link.
	slices.SortStableFunc(h.runs, func(a, b graphRun) int { return cmp.Compare(a.start, b.start) })
	var lastAction int64
	for _, ev := range h.evidence {
		if ev.Chat == chat && (ev.OID != "" || ev.Unresolved) {
			lastAction = max(lastAction, ev.Sequence)
		}
	}
	type retry struct {
		dst                *[]graphCheck
		dir, command, name string
	}
	confirmed := make(map[retry]bool)
	for _, run := range slices.Backward(h.runs) {
		dst := &data.Checks
		if run.start > lastAction {
			dst = &data.LatestChecks
		} else if c := data.nextCheckCommit(chat, run, h.evidence); c != nil {
			dst = &c.Checks
		}
		key := retry{dst, run.dir, run.command, run.check.Name}
		if (dst == &data.Checks || dst == &data.LatestChecks) && run.check.Name == "Build" {
			key.command = "make build"
		}
		known, seen := confirmed[key]
		// An inconclusive retry may hide a pass, never the last confirmed failure.
		definite := run.check.Note == ""
		confirmed[key] = known || definite
		if dst == &data.LatestChecks && run.check.Name == "Build" && key.dir != "" {
			run.check.Earlier = seen && run.check.Passed
		} else if key.dir != "" && seen && (known || !definite || run.check.Passed) {
			continue
		}
		*dst = append(*dst, run.check)
	}
}

// Keep ambiguous runs in the chat. A rebase in the same job happens after
// the original commit, so pre-commit checks belong with the original.
func (data *chatGraph) nextCheckCommit(chat string, run graphRun, evidence []graphEvidence) *graphDrawn {
	if run.dir == "" {
		return nil
	}
	var first *graphEvidence
	for i := range evidence {
		ev := &evidence[i]
		if ev.Chat != chat || ev.Sequence < run.start || ev.Machine != "" ||
			ev.OID == "" && !ev.Unresolved || ev.Dir != "" && ev.Dir != run.dir {
			continue
		}
		if first != nil && ev.Sequence != first.Sequence {
			break
		}

		if run.start == 0 || ev.Sequence < run.end || ev.Dir == "" || ev.Unresolved || ev.Time-run.when > 2*60*60 {
			return nil
		}
		if ev.Sequence == run.end && (!run.beforeCommit || first != nil || ev.ToolUseID != run.check.ToolUseID) {
			return nil
		}
		if first == nil {
			first = ev
		} else if ev.Action != "Rebased" || first.Action == "Rebased" {
			return nil
		}
	}
	if first == nil {
		return nil
	}
	return data.uniqueCommit(first.OID)
}

func (data *chatGraph) uniqueCommit(prefix string) *graphDrawn {
	var found *graphDrawn
	for _, graph := range data.Graphs {
		for i := range graph.Commits {
			c := &graph.Commits[i]
			if !strings.HasPrefix(c.OID, prefix) {
				continue
			}
			if found != nil || c.Base {
				return nil
			}
			found = c
		}
	}
	return found
}

var graphPushUpdate = regexp.MustCompile(`(?m)^ (?:\+| ) [0-9a-f]{7,64}\.{2,3}([0-9a-f]{7,64}) +\S+ -> (?:refs/heads/)?([a-zA-Z0-9_./-]+)(?: \(forced update\))?\r?$`)
