package server

import (
	"encoding/json"
	"testing"
	"time"

	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

func TestChatGraphCommitRecorded(t *testing.T) {
	local := `[{"display":{"git_evidence":[{"worktree":"/src","commits":[{"oid":"123abcd"}]}]}}]`
	vm := `[{"display":{"git_evidence":[{"machine":"other","commits":[{"oid":"123abcd"}]}]}}]`
	notice := `{"background_job_id":"job","git_evidence":[{"commits":[{"oid":"123abcd"}]}]}`
	unresolved := `[{"display":{"git_evidence":[{"unresolved":true}]}}]`
	if !graphCommitRecorded(generated.Message{Type: "user", DisplayData: &local}) ||
		!graphCommitRecorded(generated.Message{Type: "user", UserData: &notice}) {
		t.Fatal("missing local or background commit")
	}
	for _, m := range []generated.Message{
		{Type: "user", DisplayData: &vm},
		{Type: "user", DisplayData: &unresolved},
		{Type: "user", DisplayData: &local, ForkedFromMessageID: &local},
		{Type: "gitinfo", UserData: &notice},
	} {
		if graphCommitRecorded(m) {
			t.Errorf("unexpected prewarm: %+v", m)
		}
	}
}

func TestChatGraphEvidence(t *testing.T) {
	display := `[{"tool_use_id":"bash","display":{"workingDir":"/repo","git_evidence":[{"machine":"vm","worktree":"/repo","common_dir":"/main/.git","commits":[{"oid":"0123456789abcdef","subject":"ship it","branch":"feature"}]}]}}]`
	for _, tc := range []struct {
		display              *string
		oid, machine, common string
	}{
		{&display, "0123456789abcdef", "vm", "/main/.git"},
		{nil, "0123456", "", ""},
	} {
		message := llm.Message{Content: []llm.Content{
			{Type: llm.ContentTypeToolUse, ID: "bash", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"cd /repo && git commit -m x"}`)},
			{Type: llm.ContentTypeToolResult, ToolUseID: "bash", ToolResult: llm.TextContent("[feature 0123456] ship it")},
		}}
		raw, _ := json.Marshal(message)
		var h graphHistory
		h.scan("chat", []generated.Message{{Type: "user", LlmData: stringPtr(string(raw)), DisplayData: tc.display, CreatedAt: time.Unix(123, 0)}}, true)
		if len(h.evidence) != 1 {
			t.Fatalf("evidence: %+v", h.evidence)
		}
		ev := h.evidence[0]
		if ev.OID != tc.oid || ev.Machine != tc.machine || ev.CommonDir != tc.common ||
			ev.Time != 123 || ev.ToolUseID != "bash" || ev.Subject != "ship it" ||
			ev.Branch != "feature" || ev.Dir != "/repo" {
			t.Fatalf("evidence: %+v", ev)
		}
	}
}

func stringPtr(value string) *string { return &value }

func TestChatGraphActionSources(t *testing.T) {
	var h graphHistory
	row := generated.Message{MessageID: "results"}
	h.addCommitOutput("chat", row, "amend", `git -C "$WT" commit --amend`, "[branch 0123456] subject", "/other", true, nil)
	if len(h.evidence) != 1 || h.evidence[0].Dir != "" || h.evidence[0].OID != "0123456" {
		t.Fatalf("expected unscoped candidate: %+v", h.evidence)
	}
	h.recordRun(row, row.SequenceID, "push", "/repo", "git push origin main", "To example\n   1234567..0123456  main -> main", true)
	graph := graphDrawing{Commits: []graphDrawn{h.evidence[0].commit("chat")}}
	h.attachRuns("chat", &chatGraph{Graphs: []graphDrawing{graph}})
	actions := graph.Commits[0].Actions
	if len(actions) != 2 || actions[0].ToolUseID != "amend" || actions[1].ToolUseID != "push" {
		t.Fatalf("actions: %+v", actions)
	}
	h.addCommitOutput("chat", row, "quiet", `cd "$WT" && git commit -q`, "", "/other", true, nil)
	if len(h.evidence) != 2 || !h.evidence[1].Unresolved {
		t.Fatalf("missing unresolved commit: %+v", h.evidence)
	}
}

func TestChatGraphCheckSources(t *testing.T) {
	raw, err := json.Marshal(llm.Message{Content: []llm.Content{
		{Type: llm.ContentTypeToolUse, ID: "go", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"go test ./..."}`)},
		{Type: llm.ContentTypeToolUse, ID: "other", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"pwd"}`)},
		{Type: llm.ContentTypeToolResult, ToolUseID: "go", ToolResult: llm.TextContent("ok  example/pkg 0.1s")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	message := string(raw)
	job := `{"background_job_id":"job","command":"pnpm run type-check","tail":"$ tsc --noEmit","exit_code":0}`
	var h graphHistory
	h.scan("chat", []generated.Message{
		{
			Type: "user", SequenceID: 1, CreatedAt: time.Unix(1, 0), MessageID: "calls", LlmData: &message,
			DisplayData: stringPtr(`[{"tool_use_id":"go","display":{"workingDir":"/repo"}}]`),
		},
		{Type: "user", SequenceID: 4, DisplayData: stringPtr(`[{"display":{"workingDir":"/repo","background":{"jobId":"job"}}}]`)},
		{Type: "user", SequenceID: 5, MessageID: "notice", UserData: &job},
	}, true)
	h.evidence = []graphEvidence{
		{Chat: "chat", Dir: "/other", OID: "other", Sequence: 2, Time: 2},
		{Chat: "chat", Dir: "/repo", OID: "tip", Sequence: 3, Time: 3},
	}
	h.recordRun(generated.Message{SequenceID: 1, MessageID: "unknown"}, 1, "cd", "/repo", `cd "$WT" && go test ./...`, "FAIL", false)
	h.recordRun(generated.Message{SequenceID: 5, MessageID: "failed"}, 5, "a", "/repo", "go test ./...", "FAIL", false)
	h.recordRun(generated.Message{SequenceID: 6, MessageID: "rerun"}, 6, "b", "/repo", "go test ./...", "ok  example/pkg 0.1s", true)
	rows := []graphDrawn{{OID: "tip"}, {OID: "other"}}
	data := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
	h.attachRuns("chat", &data)
	if len(rows[1].Checks) != 0 || len(rows[0].Checks) != 1 || rows[0].Checks[0] != (graphCheck{Name: "Go tests", Passed: true, ID: "calls", ToolUseID: "go"}) {
		t.Fatalf("pre-commit checks: %+v", rows[0].Checks)
	}
	if len(data.Checks) != 1 || data.Checks[0].ID != "unknown" || len(data.LatestChecks) != 2 ||
		data.LatestChecks[0] != (graphCheck{Name: "Go tests", Passed: true, ID: "rerun", ToolUseID: "b"}) ||
		data.LatestChecks[1] != (graphCheck{Name: "Type checks", Passed: true, ID: "notice"}) {
		t.Fatalf("incorrect check links: %+v", data)
	}
}

func TestChatGraphUnresolvedActionStopsCheck(t *testing.T) {
	var h graphHistory
	h.recordRun(generated.Message{SequenceID: 1, CreatedAt: time.Unix(11, 0), MessageID: "test"}, 1, "go", "/repo", "go test ./...", "ok  example/pkg 0.1s", true)
	h.capture("chat", generated.Message{
		Type: "user", SequenceID: 2, CreatedAt: time.Unix(12, 0),
		DisplayData: stringPtr(`[{"display":{"git_evidence":[{"worktree":"/repo","unresolved":true}]}}]`),
	}, true)
	h.evidence = append(h.evidence, graphEvidence{Chat: "chat", Dir: "/repo", OID: "later", Sequence: 3, Time: 13})
	rows := []graphDrawn{{OID: "later"}}
	data := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
	h.attachRuns("chat", &data)
	if len(rows[0].Checks) != 0 || len(data.Checks) != 1 || data.Checks[0].ID != "test" {
		t.Fatalf("later commit: %v, unlinked: %v", rows[0].Checks, data.Checks)
	}
}

func TestChatGraphCheckAttribution(t *testing.T) {
	const check = "scripts/with-node pnpm --dir ui run type-check"
	const chain = "sed -i 's/10/100/' history.go && go test ./... && git commit -am change"
	for _, tc := range []struct {
		command      string
		seq          int64
		tool, linked string
	}{
		{chain, 1, "call", "Go tests"},
		{chain, 1, "sibling", ""},
		{"git commit -am change && go test ./...", 1, "call", ""},
		{"go test ./... && edit && git commit -am change", 1, "call", ""},
		{"cd elsewhere && " + chain, 1, "call", ""},
		{"cd /repo && go test ./...", 2, "", "Go tests"},
		{"go test ./server -run '^TestFoo$'", 2, "", "Go tests"},
		{`go test ./server -run "$PATTERN"`, 2, "", ""},
		{check + " 2>&1 &&\n" + check + ":vue", 2, "", "Type checks"},
		{"pnpm --dir ../other run type-check", 2, "", ""},
		{`pnpm --dir "/other" run type-check`, 2, "", ""},
		{"make build", 2, "", "Build"},
		{"pnpm --dir ui run lint", 2, "", "Lint"},
		{"LAZYCUE_INTEGRATION=1 go test ./test/", 2, "", "LazyCUE"},
	} {
		h := graphHistory{evidence: []graphEvidence{{Chat: "chat", Dir: "/repo", OID: "tip", Sequence: tc.seq, ToolUseID: tc.tool}}}
		h.recordRun(generated.Message{SequenceID: 1, CreatedAt: time.Unix(11, 0)}, 1, "call", "/repo", tc.command, "ok  example/pkg 0.1s", true)
		rows := []graphDrawn{{OID: "tip"}}
		data := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
		h.attachRuns("chat", &data)
		linked := rows[0].Checks
		if len(linked)+len(data.Checks) != 1 || (len(linked) == 0) != (tc.linked == "") ||
			len(linked) == 1 && (!linked[0].Passed || linked[0].Name != tc.linked) {
			t.Errorf("%s: linked %v, unlinked %v", tc.command, linked, data.Checks)
		}
	}
}

func TestChatGraphDistinctChecks(t *testing.T) {
	var h graphHistory
	row := generated.Message{SequenceID: 1, MessageID: "results"}
	h.recordRun(row, row.SequenceID, "server", "/a", "go test ./server", "FAIL", false)
	h.recordRun(row, row.SequenceID, "other", "/b", "go test ./db", "FAIL", false)
	h.recordRun(row, row.SequenceID, "db", "/a", "go test ./db", "ok  example/db 0.1s", true)
	h.recordRun(row, row.SequenceID, "pass", "/a", "pnpm run type-check", "$ tsc --noEmit", true)
	h.recordRun(row, row.SequenceID, "fail", "/a", "cd /a && pnpm run type-check", "$ tsc --noEmit", false)
	h.recordRun(row, row.SequenceID, "pipe", "/a", "pnpm run type-check | tail", "$ tsc --noEmit\nerror TS1234: broken", true)
	h.recordRun(row, row.SequenceID, "masked", "/a", "go test ./... || true", "ok  example/pkg 0.1s", true)
	h.recordRun(row, row.SequenceID, "lint", "/a", "pnpm run lint", "errors", false)
	var data chatGraph
	h.attachRuns("chat", &data)
	checks := data.LatestChecks
	if len(checks) != 5 || checks[0].Name != "Lint" || checks[0].Passed || checks[1].Passed ||
		!checks[2].Passed || checks[3].Passed || checks[4].Passed {
		t.Fatalf("incorrect retry or failure: %+v", checks)
	}
}

func TestChatGraphBuildRetries(t *testing.T) {
	h := graphHistory{evidence: []graphEvidence{{Chat: "chat", Sequence: 2, OID: "tip"}}}
	for _, dir := range []string{"/a", "/b", "/a"} {
		h.recordRun(generated.Message{SequenceID: 1}, 1, "build", dir, "make build", "", true)
	}
	h.recordRun(generated.Message{SequenceID: 1}, 1, "build", "/a", "cd /c && make build", "", true)
	var data chatGraph
	h.attachRuns("chat", &data)
	if len(data.Checks) != 3 {
		t.Fatalf("expected one build per checkout: %v", data.Checks)
	}
	h.evidence = nil
	h.recordRun(generated.Message{SequenceID: 2}, 2, "fail", "/a", "make build", "", false)
	h.recordRun(generated.Message{SequenceID: 3}, 3, "retry", "/a", "make build", "", true)
	h.attachRuns("chat", &data)
	rows := data.LatestChecks
	if len(rows) != 6 || rows[0].ToolUseID != "retry" || rows[0].Earlier || rows[1].Earlier || rows[2].Earlier || !rows[3].Earlier || rows[4].Earlier || !rows[5].Earlier {
		t.Fatalf("expected latest builds per checkout and failures, with all links retained: %v", rows)
	}
}

func TestChatGraphInvestigationSources(t *testing.T) {
	var sources graphSources
	sources.add(generated.Message{Type: "user", MessageID: "question"}, llm.UserStringMessage("why did it stall?<view_context path='private'/>"))
	sources.add(generated.Message{Type: "agent", MessageID: "first"}, llm.Message{Content: llm.TextContent("Repeated syntax checks.")})
	sources.add(generated.Message{Type: "agent", MessageID: "last"}, llm.Message{Content: llm.TextContent("Checks now pass.")})
	sources.add(generated.Message{Type: "user", MessageID: "command"}, llm.UserStringMessage("/help"))
	sources.add(generated.Message{Type: "agent", MessageID: "help"}, llm.Message{Content: llm.TextContent("Command list.")})
	turns := sources.selectTurns(true)
	if len(turns) != 2 || turns[0].Text != "why did it stall?" || turns[1].AnswerID != "last" {
		t.Fatalf("turns = %+v", turns)
	}
	g := new(chatGraph)
	in := g.graphInput(turns)
	g.applyPicks(in, graphPicks{Findings: []int{2, 1, 99}})
	if len(g.Investigation) != 1 || g.Investigation[0].ID != "first" {
		t.Fatalf("investigation = %+v", g.Investigation)
	}
	sources.add(generated.Message{Type: "user", MessageID: "choice"}, llm.UserStringMessage("1"))
	sources.add(generated.Message{Type: "agent", MessageID: "measured"}, llm.Message{Content: llm.TextContent("Stalls fell from 8 to 0.")})
	if final := sources.selectTurns(false); len(final) != 2 || final[0].AnswerID != "last" || final[1].AnswerID != "measured" {
		t.Fatalf("commit sources = %+v", final)
	}
}

func TestChatGraphCheckVerdicts(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	const cmd = "pnpm --dir ui run type-check"
	const empty = "ok  pkg 0.01s [no tests to run]"
	for _, tc := range []struct {
		command, output string
		success         bool
		name, note      string
	}{
		{"cd /repo && " + cmd, "error TS2304: unknown name", false, "Type checks", ""},
		{"cd ~/repo && " + cmd, "error TS2304: unknown name", false, "Type checks", ""},
		{"cd /repo && LAZYCUE_INTEGRATION=1 go test ./test", "--- FAIL: TestE2E", false, "LazyCUE", ""},
		{"cd /repo && go test ./server -run '^$'", "FAIL pkg [build failed]", false, "Go compile", ""},
		{"cd /repo && " + cmd, "bash: line 1: cd: /repo: No such file or directory", false, "Type checks", "cd failed"},
		{"cd /repo && " + cmd, "", false, "Type checks", "inconclusive"},
		{"make build && " + cmd, "unknown step", false, "Type checks", "inconclusive"},
		{"go test ./... -run TestRenamed", empty, true, "Go tests", "no tests ran"},
		{"go test ./...", empty + "\nok  other 0.01s", true, "Go tests", ""},
		{"go test ./... -run '^$'", empty, true, "Go compile", ""},
	} {
		var h graphHistory
		h.recordRun(generated.Message{SequenceID: 1}, 1, "first", "/repo", tc.command, "ok  pkg 0.1s", true)
		h.recordRun(generated.Message{SequenceID: 2}, 2, "retry", "/repo", tc.command, tc.output, tc.success)
		if tc.command == "cd ~/repo && "+cmd && (len(h.runs) != 2 || h.runs[1].dir != "/home/dev/repo") {
			t.Fatalf("wrong checkout: %+v", h.runs)
		}
		var data chatGraph
		h.attachRuns("chat", &data)
		var count int
		for _, c := range data.LatestChecks {
			if c.Name != tc.name {
				continue
			}
			count++
			if c.ToolUseID != "retry" || c.Note != tc.note || c.Passed != (tc.success && tc.note == "") {
				t.Errorf("%s %q: %+v", tc.command, tc.output, c)
			}
		}
		if count != 1 {
			t.Errorf("%s: %+v", tc.command, data.LatestChecks)
		}
	}
}

func TestChatGraphOverlappingJobs(t *testing.T) {
	var h graphHistory
	start := func(id string, seq int64) {
		h.capture("chat", generated.Message{Type: "user", SequenceID: seq, DisplayData: stringPtr(`[{"display":{"workingDir":"/repo","background":{"jobId":"` + id + `"}}}]`)}, true)
	}
	finish := func(id string, seq int64, status string) {
		h.capture("chat", generated.Message{Type: "user", SequenceID: seq, CreatedAt: time.Unix(seq, 0), MessageID: id, UserData: stringPtr(`{"background_job_id":"` + id + `","command":"pnpm run lint","exit_code":` + status + `}`)}, true)
	}
	start("crossing", 1)
	start("slow", 3)
	start("retry", 4)
	finish("retry", 5, "1")
	finish("slow", 6, "0")
	finish("crossing", 7, "0")
	h.evidence = []graphEvidence{{Chat: "chat", Dir: "/repo", OID: "A", Sequence: 2}, {Chat: "chat", Dir: "/repo", OID: "B", Sequence: 8}}
	h.recordRun(generated.Message{SequenceID: 3, CreatedAt: time.Unix(3, 0)}, 3, "first", "/repo", "pnpm run lint", "", true)
	rows := []graphDrawn{{OID: "A"}, {OID: "B"}}
	data := chatGraph{Graphs: []graphDrawing{{Commits: rows}}}
	h.attachRuns("chat", &data)
	if len(rows[0].Checks) != 0 || len(rows[1].Checks) != 1 || rows[1].Checks[0].ID != "retry" || rows[1].Checks[0].Passed || len(data.Checks) != 1 || data.Checks[0].ID != "crossing" {
		t.Fatalf("linked %v unlinked %v", rows, data.Checks)
	}
}

func TestChatGraphGoChain(t *testing.T) {
	const lazy = "LAZYCUE_INTEGRATION=1 go test ./test -run TestRenamed"
	const output = "ok  shelley.exe.dev/server 0.1s\nok  shelley.exe.dev/test 0.1s [no tests to run]"
	var h graphHistory
	h.recordRun(generated.Message{SequenceID: 1}, 1, "both", "/repo", "go test ./server && "+lazy, output, true)
	if len(h.runs) != 2 || !h.runs[0].check.Passed || h.runs[1].check.Name != "LazyCUE" || h.runs[1].check.Passed || h.runs[1].check.Note != "no tests ran" {
		t.Fatalf("crossed reports: %+v", h.runs)
	}
	h.runs = nil
	h.recordRun(generated.Message{SequenceID: 1}, 1, "both", "/repo", "go test ./test && "+lazy, output, true)
	if len(h.runs) != 2 || h.runs[0].check.Name != "Go tests" || h.runs[0].check.Note != "inconclusive" || h.runs[1].check.Note != "inconclusive" {
		t.Fatalf("ambiguous reports: %+v", h.runs)
	}
	h.runs = nil
	h.recordRun(generated.Message{SequenceID: 1}, 1, "both", "/repo", "go test ./server && go test ./db", "ok  mod/server 0.1s\nFAIL mod/db 0.1s", false)
	var data chatGraph
	h.attachRuns("chat", &data)
	if len(data.LatestChecks) != 2 || data.LatestChecks[0].Passed || data.LatestChecks[0].Note != "" || !data.LatestChecks[1].Passed {
		t.Fatalf("mixed verdicts: %+v", data.LatestChecks)
	}
	h.runs = nil
	h.recordRun(generated.Message{SequenceID: 1}, 1, "both", "/repo", "go test ./server/ -run TestRenamed && go test ./db/", "ok mod/server 0.1s [no tests to run]\nFAIL mod/db 0.1s", false)
	if len(h.runs) != 2 || h.runs[0].check.Note != "no tests ran" || h.runs[1].check.Note != "" || h.runs[1].check.Passed {
		t.Fatalf("empty and failed: %+v", h.runs)
	}
}

func TestChatGraphScriptEvidence(t *testing.T) {
	const log = "UI built in 1s\ngo build -o bin/shelley ./cmd/shelley"
	const failure = log + "\nmake: *** [Makefile:29: build] Error 1"
	for _, tc := range []struct{ script, output, failed string }{
		{"make build 2>&1 | tail -20", failure, "Build"},
		{"make build; ls bin", failure, "Build"},
		{"make build; echo $PWD", log, ""},
		{"pnpm --dir ui run lint || exit 1; echo 'UI checks passed'", "UI: lint\nUI checks passed", ""},
		{"cat <<'EOF'\ngo test ./db\nFAIL mod/db\nEOF\necho done", "go test ./db\nFAIL mod/db", ""},
	} {
		var h graphHistory
		h.recordRun(generated.Message{SequenceID: 1}, 1, "script", "/repo", tc.script, tc.output, true)
		if tc.failed == "" && len(h.runs) == 0 {
			continue
		}
		if len(h.runs) != 1 || h.runs[0].dir != "" || h.runs[0].check != (graphCheck{Name: tc.failed, ToolUseID: "script"}) {
			t.Errorf("%q: %+v", tc.script, h.runs)
		}
	}
}

func TestChatGraphScriptFailures(t *testing.T) {
	var ambiguous graphHistory
	ambiguous.recordRun(generated.Message{SequenceID: 1}, 1, "script", "/repo", "go test ./server\ngo test ./db", "ok mod/server 0.1s", true)
	for _, run := range ambiguous.runs {
		if run.check.Passed {
			t.Fatalf("shared output credited as a pass: %+v", run.check)
		}
	}
	for _, script := range []string{
		"go test ./server\ngo test ./db",
		"echo 'go test'; go test ./db",
		"python3 - <<'PY'\nprint(1)\nPY\ngo test ./db",
		"go test ./db && go test ./db",
		"go test ./... && go test ./db",
	} {
		var h graphHistory
		h.recordRun(generated.Message{SequenceID: 1}, 1, "old", "/repo", "go test ./db", "ok mod/db 0.1s", true)
		h.recordRun(generated.Message{SequenceID: 2}, 2, "script", "/repo", script, "ok mod/server 0.1s\nFAIL mod/db 0.1s", false)
		var data chatGraph
		h.attachRuns("chat", &data)
		got := data.LatestChecks
		if len(got) != 2 || h.runs[1].dir != "" || got[0].ToolUseID != "script" || got[0].Note != "" || got[0].Passed || !got[1].Passed {
			t.Errorf("%q: %+v", script, got)
		}
	}
}

func TestChatGraphRetryEvidence(t *testing.T) {
	const plain = "go test ./server"
	const race = "GOFLAGS=-race " + plain
	for _, prefix := range []string{"", "cd /repo && "} {
		var h graphHistory
		run := func(id, cmd, out string, pass bool) {
			seq := int64(len(h.runs) + 1)
			h.recordRun(generated.Message{SequenceID: seq}, seq, id, "/repo", prefix+cmd, out, pass)
		}
		expect := func(want string) {
			var data chatGraph
			h.attachRuns("chat", &data)
			var got string
			for _, c := range data.LatestChecks {
				got += c.ToolUseID
			}
			if got != want {
				t.Fatalf("%q: want %q, got %+v", prefix, want, data.LatestChecks)
			}
		}
		run("A", race, "FAIL", false)
		run("B", plain, "ok server 0.1s", true)
		expect("BA")
		run("C", race, "FAIL", false)
		expect("CB")
		if prefix == "" {
			continue
		}
		run("D", race, "go: errors parsing go.mod", false)
		expect("DCB")
		run("E", race, "ok server 0.1s", true)
		run("F", race, "go: errors parsing go.mod", false)
		expect("FB")
	}
}
