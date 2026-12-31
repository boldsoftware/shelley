package server

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/claudetool/bashkit"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

const maxGraphEvidenceMessages = 20000

type graphEvidence struct {
	ToolUseID, CommonDir                              string
	Action                                            string
	Sequence                                          int64
	Unresolved                                        bool
	Quiet, Captured                                   bool
	Chat, Message, Machine, Dir, OID, Branch, Subject string
	Time                                              int64
	Chapter                                           *graphExcerpt
}

type graphStart struct {
	seq int64
	dir string
}

type graphHistory struct {
	model    string
	sources  graphSources
	evidence []graphEvidence
	runs     []graphRun
	pushes   []graphPush
	jobs     map[string]graphStart
}

// Background completions and compacted messages keep their Git evidence
// even when the original bash input is no longer available.
func (h *graphHistory) capture(chat string, row generated.Message, root bool) map[string]claudetool.BashDisplayData {
	add := func(toolID string, items []claudetool.GitEvidence) {
		for _, ev := range items {
			action := graphEvidence{
				Chat: chat, Message: row.MessageID, Sequence: row.SequenceID, Time: row.CreatedAt.Unix(),
				ToolUseID: toolID, Machine: ev.Machine, Dir: ev.Worktree, CommonDir: ev.CommonDir, Captured: true,
			}
			if ev.Unresolved {
				missing := action
				missing.Unresolved = true
				h.evidence = append(h.evidence, missing)
			}
			for _, c := range ev.Commits {
				action.OID, action.Action, action.Branch, action.Subject = c.OID, c.Action, c.Branch, c.Subject
				h.evidence = append(h.evidence, action)
			}
		}
	}
	if row.UserData != nil && strings.Contains(*row.UserData, `"background_job_id"`) {
		var job backgroundJobUserData
		if json.Unmarshal([]byte(*row.UserData), &job) == nil && job.BackgroundJobID != "" && !job.CheckIn {
			add("", job.GitEvidence)
			if !job.StoppedByUser && job.ExitCode != nil {
				start := h.jobs[job.BackgroundJobID]
				dir := start.dir
				if root {
					h.recordRun(row, start.seq, "", dir, job.Command, job.Tail, *job.ExitCode == 0)
				}
				if dir != "" {
					h.addCommitOutput(chat, row, "", job.Command, job.Tail, dir, *job.ExitCode == 0, job.GitEvidence)
				}
			}
		}
	}
	var displays []struct {
		ToolUseID string                     `json:"tool_use_id"`
		Display   claudetool.BashDisplayData `json:"display"`
	}
	if row.Type != "user" || row.DisplayData == nil || json.Unmarshal([]byte(*row.DisplayData), &displays) != nil {
		return nil
	}
	byID := make(map[string]claudetool.BashDisplayData, len(displays))
	for _, item := range displays {
		add(item.ToolUseID, item.Display.GitEvidence)
		if bg := item.Display.Background; bg != nil {
			if h.jobs == nil {
				h.jobs = make(map[string]graphStart)
			}
			h.jobs[bg.JobID] = graphStart{row.SequenceID, item.Display.WorkingDir}
		}
		byID[item.ToolUseID] = item.Display
	}
	return byID
}

func graphCommitRecorded(m generated.Message) bool {
	if m.Type != "user" || m.ForkedFromMessageID != nil {
		return false
	}
	if !strings.Contains(derefString(m.DisplayData), `"git_evidence"`) && !strings.Contains(derefString(m.UserData), `"git_evidence"`) {
		return false
	}
	var h graphHistory
	h.capture("", m, false)
	return slices.ContainsFunc(h.evidence, func(e graphEvidence) bool { return e.Machine == "" && e.OID != "" })
}

var (
	gitCommitOutput = regexp.MustCompile(`(?m)^\[([^\]]+)\s+([0-9a-f]{7,64})\]\s+(.+)$`)
	gitAmend        = regexp.MustCompile(`\bgit\s+(?:-C\s+\S+\s+)?commit\b[^;&\n]*\s--amend(?:\s|$)`)
	gitRebaseLog    = regexp.MustCompile(`\bgit\s+(?:-C\s+\S+\s+)?rebase\b[^;&\n]*(?:&&|;|\n)\s*git\s+(?:-C\s+\S+\s+)?log\s+(?:-\d+\s+)?--oneline\b`)
	gitRebasedTip   = regexp.MustCompile(`(?:^|[\r\n])Successfully rebased and updated refs/heads/(\S+)\.\r?\n([0-9a-f]{7,64}) (?:\(HEAD -> [^)]+\) )?([^\r\n]+)`)
	gitLogTip       = regexp.MustCompile(`(?m)^([0-9a-f]{7,64}) ([^\n]+)$`)
	gitQuietLog     = regexp.MustCompile(`(?s)\bgit\s+(?:commit\s+[^\n]*?(?:-q\b|--quiet)|cherry-pick\s+[0-9a-f]+).*?\bgit\s+(?:-C\s+\S+\s+)?log\s+(?:-[0-9]+\s+)?(?:--oneline|--format=['"]?%h %s)`)
)

// Read each conversation once for Git actions, test runs and chapter dates.
// Only the root chat owns links to tool output in its transcript.
func (s *Server) readGraphHistory(ctx context.Context, chat string) (*graphHistory, error) {
	root, err := s.db.GetConversationByID(ctx, chat)
	if err != nil {
		return nil, err
	}
	themes, err := s.db.GetConversationThemes(ctx, chat)
	if err != nil {
		return nil, err
	}
	h := &graphHistory{model: derefString(root.Model)}
	titles := make(map[string]string, len(themes.Chapters))
	type chapter struct {
		start int64
		link  graphExcerpt
	}
	var chapters []chapter
	for _, ch := range themes.Chapters {
		titles[ch.MessageID] = ch.Title
	}
	queue := []generated.Conversation{*root}
	for len(queue) > 0 {
		conv := queue[0]
		queue = queue[1:]
		rows, err := s.db.ListMessages(ctx, conv.ConversationID)
		if err != nil {
			return nil, err
		}
		if conv.ConversationID == chat && len(titles) > 0 {
			for _, row := range rows {
				if title, ok := titles[row.MessageID]; ok {
					chapters = append(chapters, chapter{row.CreatedAt.Unix(), graphExcerpt{row.MessageID, title}})
				}
			}
		}
		h.scan(conv.ConversationID, rows, conv.ConversationID == chat)
		if conv.Cwd != nil {
			h.evidence = append(h.evidence, graphEvidence{Dir: *conv.Cwd})
		}
		children, err := s.db.GetSubagents(ctx, conv.ConversationID)
		if err != nil {
			return nil, err
		}
		queue = append(queue, children...)
	}
	slices.SortStableFunc(h.evidence, func(a, b graphEvidence) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), strings.Compare(a.Chat, b.Chat), cmp.Compare(a.Sequence, b.Sequence))
	})
	var current *graphExcerpt
	for i, ev := range h.evidence {
		for len(chapters) > 0 && chapters[0].start <= ev.Time {
			current, chapters = &chapters[0].link, chapters[1:]
		}
		h.evidence[i].Chapter = current
	}
	return h, nil
}

func (ev graphEvidence) commit(chat string) graphDrawn {
	c := graphDrawn{OID: ev.OID, Subject: ev.Subject, Branch: ev.Branch, Chapter: ev.Chapter}
	if ev.Chat == chat {
		c.recorded = ev.Sequence
		if ev.Action != "" {
			c.Actions = []graphAction{{ID: ev.Message, ToolUseID: ev.ToolUseID, Label: ev.Action}}
		}
	}
	return c
}

func (h *graphHistory) scan(chat string, rows []generated.Message, root bool) {
	type call struct {
		command string
		seq     int64
	}
	calls := map[string]call{}

	for i, row := range rows {
		if row.ForkedFromMessageID != nil {
			continue
		}
		// Keep the Git scan bounded even when one user turn contains thousands of calls.
		recent := i >= len(rows)-maxGraphEvidenceMessages
		if !recent && !root {
			continue
		}
		if recent && row.Type == "gitinfo" && row.UserData != nil {
			// A checkout's HEAD may have changed outside this conversation.
			var hint struct{ Machine, Worktree string }
			if json.Unmarshal([]byte(*row.UserData), &hint) == nil && hint.Worktree != "" {
				h.evidence = append(h.evidence, graphEvidence{Dir: hint.Worktree, Machine: hint.Machine})
			}
			continue
		}
		message, err := parseLLMData(row.LlmData)
		if root && err == nil {
			h.sources.add(row, *message)
		}
		if !recent {
			continue
		}
		displays := h.capture(chat, row, root)
		if err != nil {
			continue
		}
		for _, c := range message.Content {
			switch c.Type {
			case llm.ContentTypeToolUse:
				var input struct{ Command string }
				if c.ToolName == "bash" && c.ID != "" && json.Unmarshal(c.ToolInput, &input) == nil {
					calls[c.ID] = call{input.Command, row.SequenceID}
				}
			case llm.ContentTypeToolResult:
				started, ok := calls[c.ToolUseID]
				if !ok {
					continue
				}
				display := displays[c.ToolUseID]
				if bg := display.Background; bg != nil {
					h.jobs[bg.JobID] = graphStart{started.seq, display.WorkingDir}
					continue // The completion notice has the exit status and output.
				}
				success := !c.ToolError && (display.ExitCode == nil || *display.ExitCode == 0)
				output := messageTextContent(&llm.Message{Content: c.ToolResult})
				if root {
					h.recordRun(row, started.seq, c.ToolUseID, display.WorkingDir, started.command, output, success)
				}
				h.addCommitOutput(chat, row, c.ToolUseID, started.command, output, display.WorkingDir, success, display.GitEvidence)
			}
		}
	}
}

func (h *graphHistory) addCommitOutput(chat string, row generated.Message, toolID, command, output, dir string, success bool, captured []claudetool.GitEvidence) {
	if !strings.Contains(command, "git") || dir != "" && !filepath.IsAbs(dir) {
		return
	}
	home, _ := os.UserHomeDir()
	_, dirs, unknown := bashkit.GitDirsAndCommits(command, cmp.Or(dir, "/"), home)
	if !unknown && len(dirs) == 0 {
		return
	}
	if !unknown && len(captured) > 0 && !slices.ContainsFunc(captured, func(ev claudetool.GitEvidence) bool {
		return ev.Unresolved && ev.Machine == ""
	}) {
		return
	}
	// Never assume a command through "$WT" ran in the shell's starting directory.
	// An unscoped ID must resolve uniquely across the chat's known repositories.
	fallbackDir := ""
	if !unknown && len(dirs) == 1 && (dir != "" || dirs[0] != "/") {
		fallbackDir = dirs[0]
	}
	start := len(h.evidence)
	add := func(branch, oid, subject, action string, quiet bool) {
		h.evidence = append(h.evidence, graphEvidence{
			Chat: chat, Message: row.MessageID, ToolUseID: toolID, Sequence: row.SequenceID, Time: row.CreatedAt.Unix(),
			Dir: fallbackDir, Branch: branch, OID: oid, Subject: subject, Action: action, Quiet: quiet,
		})
	}
	// Before git_evidence was persisted, successful git commit output still
	// provides a conservative, command-linked historical record.
	matches := gitCommitOutput.FindAllStringSubmatch(output, -1)
	action := ""
	if len(matches) == 1 && gitAmend.MatchString(command) {
		action = "Amended"
	}
	for _, m := range matches {
		add(m[1], m[2], m[3], action, false)
	}
	// A commit and its rebase can share one bash result. Only take the tip
	// printed immediately after success, subject to the same Git checks as -q.
	if success && len(dirs) == 1 && gitRebaseLog.MatchString(command) && strings.Contains(output, "Rebasing (") {
		if m := gitRebasedTip.FindStringSubmatch(output); m != nil {
			add(m[1], m[2], m[3], "Rebased", true)
		}
	}
	// Quiet commits often print only the subsequent log. Keep the head,
	// not all the history printed below it; verify time and subject in Git.
	if success && len(h.evidence) == start && gitQuietLog.MatchString(command) {
		if match := gitLogTip.FindStringSubmatch(output); match != nil {
			add("", match[1], match[2], "", true)
		}
	}
	if success && unknown && len(h.evidence) == start {
		h.evidence = append(h.evidence, graphEvidence{Chat: chat, Message: row.MessageID, Sequence: row.SequenceID, Time: row.CreatedAt.Unix(), Unresolved: true})
	}
}
