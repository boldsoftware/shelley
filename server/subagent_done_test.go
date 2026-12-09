package server

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/llm/predictable"
)

// subagentDoneFixture sets up a parent conversation with an active manager and
// a child subagent conversation whose manager comes from
// getOrCreateConversationManager. It records a final assistant text
// message into the subagent's DB as the subagent's latest response.
type subagentDoneFixture struct {
	server   *Server
	database *db.DB
	llmSvc   *predictable.Service

	parentID    string
	parentMgr   *ConversationManager
	subagentID  string
	subagentMgr *ConversationManager
	subSlug     string
	subResponse string
}

func newSubagentDoneFixture(t *testing.T, subResponse string) *subagentDoneFixture {
	t.Helper()
	server, database, ps := newTestServer(t)

	ctx := t.Context()

	// Parent conversation.
	parentConv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	parentMgr, err := server.getOrCreateConversationManager(ctx, parentConv.ConversationID, "")
	if err != nil {
		t.Fatalf("get parent manager: %v", err)
	}

	// Subagent conversation, parented to the above. Use CreateSubagentConversation
	// so ParentConversationID is set.
	slug := "sub-test"
	subConv, err := database.CreateSubagentConversation(ctx, slug, parentConv.ConversationID, nil)
	if err != nil {
		t.Fatalf("create subagent conv: %v", err)
	}

	subagentMgr, err := server.getOrCreateConversationManager(ctx, subConv.ConversationID, "")
	if err != nil {
		t.Fatalf("get subagent manager: %v", err)
	}

	// Record a final assistant text message on the subagent so lastAssistantText
	// has something to read. Write it straight to the DB: recording it as a
	// turn's end would also start a queue drain that could run late, in the
	// middle of a turn the test starts.
	assistantMsg := llm.Message{
		Role:      llm.MessageRoleAssistant,
		Content:   []llm.Content{{Type: llm.ContentTypeText, Text: subResponse}},
		EndOfTurn: true,
	}
	if _, err := database.CreateMessage(ctx, db.CreateMessageParams{
		ConversationID: subConv.ConversationID,
		Type:           db.MessageTypeAgent,
		LLMData:        assistantMsg,
	}); err != nil {
		t.Fatalf("record subagent assistant: %v", err)
	}

	return &subagentDoneFixture{
		server:      server,
		database:    database,
		llmSvc:      ps,
		parentID:    parentConv.ConversationID,
		parentMgr:   parentMgr,
		subagentID:  subConv.ConversationID,
		subagentMgr: subagentMgr,
		subSlug:     slug,
		subResponse: subResponse,
	}
}

// A reply stays in the child. Wake it once only after other work is done.
func TestSubagentUnreportedReplyNudgesChild(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	job := testBackgroundJob(t, child.ConversationID)
	if err := server.recordBackgroundJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, "echo: waiting for the tests", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, "echo: waiting for the tests")))

	// The job's notice wakes the child, which forgets message_parent.
	if err := server.reportBackgroundJobExit(ctx, job); err != nil {
		t.Fatal(err)
	}
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, backgroundJobNotice(job)))

	waitForSubagentNudge(t, server, database, held, parent, child)
	var texts []string
	for _, row := range listMessages(t, database, child.ConversationID) {
		if row.Type != string(db.MessageTypeAgent) {
			continue
		}
		msg, err := convertToLLMMessage(row)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, messageText(msg))
	}
	if len(texts) != 3 || texts[0] != "waiting for the tests" || texts[1] != "edit predictable.go to add a response for that one..." {
		t.Fatalf("child replies = %q, want original replies plus the nudge reply", texts)
	}
}

func TestSubagentFailedToolNudgesChild(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	const prompt = "bash: exit 1"
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, prompt, "predictable", ""); err != nil {
		t.Fatal(err)
	}
	text := parentMessage(parent, prompt)
	held.waitCall(t, text).Release()
	afterTool := held.waitCall(t, text)
	found := false
	for _, msg := range afterTool.request.Messages {
		for _, c := range msg.Content {
			found = found || (c.Type == llm.ContentTypeToolResult && c.ToolError)
		}
	}
	if !found {
		t.Fatal("the model did not see a failed tool result")
	}
	afterTool.Release()
	waitForSubagentNudge(t, server, database, held, parent, child)
}

func waitForSubagentNudge(t *testing.T, server *Server, database *db.DB, held *heldLLMService, parent, child *generated.Conversation) {
	t.Helper()
	wrapped := "<shelley_subagent_work_nudge>\n" + nudgeSubagentText + "\n</shelley_subagent_work_nudge>"
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, wrapped))
	if reports, warnings := childReports(t, database, child.ConversationID); reports != 0 || len(warnings) != 0 {
		t.Fatalf("child made %d reports with warnings %q", reports, warnings)
	}
	if got := listMessages(t, database, parent.ConversationID); len(got) != 0 {
		t.Fatalf("parent has %d messages; the nudge must stay in the child", len(got))
	}
	count := 0
	for _, row := range listMessages(t, database, child.ConversationID) {
		var data interruptedSubagentUserData
		if json.Unmarshal([]byte(derefString(row.UserData)), &data) == nil && data.Nudge {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("child got %d nudges, want one", count)
	}
}

func TestOwesReport(t *testing.T) {
	row := func(typ db.MessageType, m llm.Message, userData string) generated.Message {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		row := generated.Message{Type: string(typ), LlmData: strPtr(string(data)), ExcludedFromContext: m.ExcludedFromContext}
		if userData != "" {
			row.UserData = &userData
		}
		return row
	}
	prompt := row(db.MessageTypeUser, llm.UserStringMessage("go"), `{"sender_conversation_id":"p","sender_relationship":"parent"}`)
	typed := row(db.MessageTypeUser, llm.UserStringMessage("and you?"), "")
	legacyPrompt := row(db.MessageTypeUser, llm.UserStringMessage("go"), "")
	notice := row(db.MessageTypeUser, llm.UserStringMessage("job done"), `{"background_job_id":"j"}`)
	parentMessage := row(db.MessageTypeUser, llm.UserStringMessage("also this"), `{"sender_conversation_id":"p","sender_relationship":"parent"}`)
	reply := row(db.MessageTypeAgent, llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{llm.StringContent("ok")}, EndOfTurn: true}, "")
	report := func(id string, endTurn bool) generated.Message {
		input, _ := json.Marshal(map[string]any{"text": "r", "end_turn": endTurn})
		return row(db.MessageTypeAgent, llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{ID: id, Type: llm.ContentTypeToolUse, ToolName: "message_parent", ToolInput: input}}}, "")
	}
	result := func(id string, failed bool) generated.Message {
		return row(db.MessageTypeUser, llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{Type: llm.ContentTypeToolResult, ToolUseID: id, ToolError: failed}}}, "")
	}
	marker := row(db.MessageTypeAgent, llm.Message{Role: llm.MessageRoleAssistant, EndOfTurn: true, ExcludedFromContext: true}, "")
	for _, tc := range []struct {
		name string
		msgs []generated.Message
		want bool
	}{
		{"prompt", []generated.Message{prompt}, true},
		{"final report", []generated.Message{prompt, report("a", true), result("a", false), marker, notice}, false},
		{"progress report", []generated.Message{prompt, report("a", false), result("a", false)}, true},
		{"failed final report", []generated.Message{prompt, report("a", true), result("a", true)}, true},
		{"report before this prompt", []generated.Message{prompt, report("a", true), result("a", false), marker, prompt}, true},
		{"job notice after a reply", []generated.Message{prompt, reply, notice}, true},
		{"parent message after a report", []generated.Message{prompt, report("a", true), result("a", false), marker, parentMessage}, true},
		{"user message after a report", []generated.Message{prompt, report("a", true), result("a", false), marker, typed}, false},
		{"user message before a report", []generated.Message{prompt, typed}, true},
		// Prompts sent before RunSubagent marked them read as the user's.
		{"unmarked prompt", []generated.Message{legacyPrompt, reply, typed}, false},
	} {
		if got := owesReport(tc.msgs); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// The parent's prompts carry its provenance, so the child's model and UI can
// tell them from what the user types into the child directly. A reply to the
// user stays in the child once the parent has its report.
func TestSubagentReplyToUserStaysPut(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	const prompt = "message_parent_final: done"
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, prompt, "predictable", ""); err != nil {
		t.Fatal(err)
	}
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, prompt)))
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentMessage(child, "done")))

	response := postBtwChat(t, server, child.ConversationID, ChatRequest{Message: "echo: and the time?", Model: "predictable"})
	requireBtwStatus(t, response, 202)
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, "echo: and the time?"))

	if got := subagentTexts(t, database, parent.ConversationID); !slices.Equal(got, []string{"done"}) {
		t.Fatalf("parent heard %q, want only the report", got)
	}
	for _, m := range listMessages(t, database, child.ConversationID) {
		if m.Type == string(db.MessageTypeWarning) {
			t.Fatalf("child warned %q; the reply to the user was reported", derefString(m.UserData))
		}
	}
}

// A child with a queued message takes it in its next turn, so its parent
// is not told it stopped.
func TestSubagentErrorWithQueuedMessageGoesOn(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewSubagentRunner(server)
	if _, err := runner.RunSubagent(ctx, child.ConversationID, "error: boom", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	call := held.waitCall(t, parentMessage(parent, "error: boom"))
	if _, err := runner.RunSubagent(ctx, child.ConversationID, "echo: follow-up", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	call.Release()
	waitForErrorRow(t, database, child.ConversationID)
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, "echo: follow-up")))
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 0 {
		t.Fatalf("parent was told %+v, want no notice", told)
	}
}

// A queue blocked behind a transcription may start no turn, so the parent
// is told.
func TestSubagentErrorWithBlockedQueueTellsParent(t *testing.T) {
	for _, state := range []db.QueuedMessageState{db.QueuedMessageStateFailed, db.QueuedMessageStateWorking} {
		t.Run(string(state), func(t *testing.T) { testSubagentErrorWithBlockedQueue(t, state) })
	}
}

func testSubagentErrorWithBlockedQueue(t *testing.T, state db.QueuedMessageState) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, "error: boom", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	call := held.waitCall(t, parentMessage(parent, "error: boom"))
	blocked := db.QueuedMessage{ID: "q1", Kind: db.QueuedMessageKindTranscription, State: state}
	if _, err := database.AppendQueuedMessage(ctx, child.ConversationID, blocked, db.SentDraft{}); err != nil {
		t.Fatal(err)
	}
	call.Release()
	errText := messageText(waitForErrorRow(t, database, child.ConversationID))
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentErrorNotice(child, errText)))
}

// The child queues the notice without waiting on the parent's loop, which
// can itself be waiting on the child: here the parent holds its lifecycle
// lock, as while a Stop tears down its loop.
func TestSubagentErrorDoesNotWaitOnParent(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	parentManager, err := server.getOrCreateConversationManager(ctx, parent.ConversationID, "")
	if err != nil {
		t.Fatal(err)
	}
	parentManager.loopLifecycleMu.Lock()
	locked := true
	defer func() {
		if locked {
			parentManager.loopLifecycleMu.Unlock()
		}
	}()
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, "error: boom", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	held.waitCall(t, parentMessage(parent, "error: boom")).Release()
	errText := messageText(waitForErrorRow(t, database, child.ConversationID))
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 1 || told[0].ChildID != child.ConversationID {
		t.Fatalf("parent notices %+v, want the child's, queued with its error row", told)
	}

	locked = false
	parentManager.loopLifecycleMu.Unlock()
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentErrorNotice(child, errText)))
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 1 {
		t.Fatalf("parent notices %+v, want one", told)
	}
}

// After a final report, a turn the parent didn't ask for (here a background
// job's notice) ends without disturbing the parent.
func TestSubagentReplyAfterFinalReportStaysPut(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewSubagentRunner(server)
	report := func(text string) {
		t.Helper()
		prompt := "message_parent_final: " + text
		if _, err := runner.RunSubagent(ctx, child.ConversationID, prompt, "predictable", ""); err != nil {
			t.Fatal(err)
		}
		releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, prompt)))
		releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentMessage(child, text)))
	}
	report("all done")

	job := testBackgroundJob(t, child.ConversationID)
	if err := server.recordBackgroundJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := server.reportBackgroundJobExit(ctx, job); err != nil {
		t.Fatal(err)
	}
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, backgroundJobNotice(job)))

	report("second")
	if got := subagentTexts(t, database, parent.ConversationID); !slices.Equal(got, []string{"all done", "second"}) {
		t.Fatalf("parent heard %q, want only the two reports", got)
	}
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 0 {
		t.Fatalf("parent was told %+v, want no notice", told)
	}
}

// A turn that fails before the final report leaves the child idle, so the
// parent is told at once, like a message_parent report. The child stays put;
// the nudge is for normal turn endings.
func TestSubagentErrorTellsParent(t *testing.T) {
	for _, tc := range []struct {
		prompt    string
		errorType llm.ErrorType
		want      string // what the parent must be told
	}{
		{"error: boom", llm.ErrorTypeLLMRequest, "boom"},
		{"maxTokens", llm.ErrorTypeTruncation, "truncated"},
		{"refusal", llm.ErrorTypeRefusal, "declined"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			server, database, held, parent := newBtwTest(t)
			ctx := t.Context()
			child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, tc.prompt, "predictable", ""); err != nil {
				t.Fatal(err)
			}
			held.waitCall(t, parentMessage(parent, tc.prompt)).Release()
			errorRow := waitForErrorRow(t, database, child.ConversationID)
			if errorRow.ErrorType != tc.errorType {
				t.Fatalf("child error row = %+v, want %s", errorRow, tc.errorType)
			}
			errText := messageText(errorRow)
			if !strings.Contains(errText, tc.want) {
				t.Fatalf("child error %q does not say %q", errText, tc.want)
			}

			releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentErrorNotice(child, errText)))
			if told := subagentNotices(t, database, parent.ConversationID); len(told) != 1 || told[0].ChildID != child.ConversationID || told[0].Error != errText {
				t.Fatalf("parent notices %+v, want one naming the child and its error", told)
			}

			if queue, err := database.GetQueuedMessages(ctx, child.ConversationID); err != nil || len(queue) != 0 {
				t.Fatalf("failed turn queued a retry: %v, %v", queue, err)
			}
			if rows := listMessages(t, database, child.ConversationID); rows[len(rows)-1].Type != string(db.MessageTypeError) {
				t.Fatal("failed turn did not stay put")
			}
		})
	}
}

// After a final report, a turn the parent didn't ask for (here a background
// job's notice) that ends with an error stays put, like one that ends with
// a reply.
func TestSubagentErrorAfterFinalReportStaysPut(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewSubagentRunner(server)
	report := func(text string) {
		t.Helper()
		prompt := "message_parent_final: " + text
		if _, err := runner.RunSubagent(ctx, child.ConversationID, prompt, "predictable", ""); err != nil {
			t.Fatal(err)
		}
		releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, prompt)))
		releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentMessage(child, text)))
	}
	report("all done")

	job := testBackgroundJob(t, child.ConversationID)
	if err := server.recordBackgroundJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	held.Service = failingLLMService{held.Service, backgroundJobNotice(job)}
	if err := server.reportBackgroundJobExit(ctx, job); err != nil {
		t.Fatal(err)
	}
	held.waitCall(t, backgroundJobNotice(job)).Release()
	waitForErrorRow(t, database, child.ConversationID)

	// The next report is the parent's next wake.
	report("second")
	if got := subagentTexts(t, database, parent.ConversationID); !slices.Equal(got, []string{"all done", "second"}) {
		t.Fatalf("parent heard %q, want only the two reports", got)
	}
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 0 {
		t.Fatalf("parent was told %+v, want no notice", told)
	}
	if reports, warnings := childReports(t, database, child.ConversationID); reports != 2 || len(warnings) != 0 {
		t.Fatalf("child made %d reports with warnings %q, want just the two real ones", reports, warnings)
	}
}

// A child whose parent was stopped keeps its error to itself and ends its
// turn cleanly.
func TestSubagentErrorWithStoppedParentStaysPut(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewSubagentRunner(server)
	if _, err := runner.RunSubagent(ctx, child.ConversationID, "error: boom", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	call := held.waitCall(t, parentMessage(parent, "error: boom"))
	server.mu.Lock()
	server.stoppedParents[parent.ConversationID] = true
	server.mu.Unlock()
	call.Release()
	waitForErrorRow(t, database, child.ConversationID)
	conv, err := database.GetConversationByID(ctx, parent.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	if conv.AgentWorking || conv.QueuedMessages != "[]" {
		t.Fatalf("stopped parent restarted: working=%v queued=%s", conv.AgentWorking, conv.QueuedMessages)
	}

	// New delegated work reopens the parent; its report is the parent's first wake.
	if _, err := runner.RunSubagent(ctx, child.ConversationID, "message_parent_final: later", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	releaseAndWaitIdle(t, server, child.ConversationID, held.waitCall(t, parentMessage(parent, "message_parent_final: later")))
	releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, subagentMessage(child, "later")))
	if got := subagentTexts(t, database, parent.ConversationID); !slices.Equal(got, []string{"later"}) {
		t.Fatalf("parent heard %q, want only the later report", got)
	}
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 0 {
		t.Fatalf("parent was told %+v, want no notice", told)
	}
	if reports, warnings := childReports(t, database, child.ConversationID); reports != 1 || len(warnings) != 0 {
		t.Fatalf("child made %d reports with warnings %q, want just the real one", reports, warnings)
	}
}

// A parent stopped after the notice was queued is left to the Stop, which
// clears its queue: the wake must not start a turn, even in a parent with
// no manager when Stop looked for one.
func TestSubagentNoticeSkipsParentStoppedSince(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = database.QueriesTx(ctx, func(q *generated.Queries) error {
		target, err := q.GetConversation(ctx, parent.ConversationID)
		if err != nil {
			return err
		}
		return queueSubagentNotice(ctx, q, target, interruptedSubagentUserData{ChildID: child.ConversationID, Error: "boom", Text: "stopped"})
	})
	if err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	server.stoppedParents[parent.ConversationID] = true
	server.mu.Unlock()

	server.wakeParent(ctx, parent.ConversationID)
	server.mu.Lock()
	_, managed := server.activeConversations[parent.ConversationID]
	server.mu.Unlock()
	if !managed {
		t.Fatal("no parent manager for a later Stop to find")
	}
	// A wrongful wake would take the notice into an LLM call within moments.
	time.Sleep(100 * time.Millisecond)
	held.mu.Lock()
	arrived := slices.Clone(held.arrived)
	held.mu.Unlock()
	if len(arrived) != 0 {
		t.Fatalf("stopped parent made LLM calls: %+v", arrived)
	}
	if queue, err := database.GetQueuedMessages(ctx, parent.ConversationID); err != nil || len(queue) != 1 {
		t.Fatalf("parent queue %+v (%v), want the notice still queued, for Stop to clear", queue, err)
	}
}

// A child whose parent was archived keeps its error to itself.
func TestSubagentErrorWithArchivedParentStaysPut(t *testing.T) {
	server, database, held, parent := newBtwTest(t)
	ctx := t.Context()
	child, err := database.CreateSubagentConversation(ctx, "quiet-child", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSubagentRunner(server).RunSubagent(ctx, child.ConversationID, "error: boom", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	call := held.waitCall(t, parentMessage(parent, "error: boom"))
	if _, err := database.ArchiveConversation(ctx, parent.ConversationID); err != nil {
		t.Fatal(err)
	}
	call.Release()
	waitForErrorRow(t, database, child.ConversationID)
	if told := subagentNotices(t, database, parent.ConversationID); len(told) != 0 {
		t.Fatalf("archived parent was told %+v, want no notice", told)
	}
}

// failingLLMService fails the request whose last user text is prompt.
type failingLLMService struct {
	llm.Service
	prompt string
}

func (s failingLLMService) Do(ctx context.Context, request *llm.Request) (*llm.Response, error) {
	if lastRequestUserText(request) == s.prompt {
		return nil, errors.New("boom")
	}
	return s.Service.Do(ctx, request)
}

// waitForErrorRow waits for the conversation's one error row and returns it.
func waitForErrorRow(t *testing.T, database *db.DB, conversationID string) llm.Message {
	t.Helper()
	var rows []llm.Message
	waitFor(t, 5*time.Second, func() bool {
		rows = nil
		for _, m := range listMessages(t, database, conversationID) {
			if m.Type != string(db.MessageTypeError) {
				continue
			}
			msg, err := convertToLLMMessage(m)
			if err != nil {
				t.Fatal(err)
			}
			rows = append(rows, msg)
		}
		return len(rows) > 0
	})
	if len(rows) != 1 {
		t.Fatalf("child has %d error rows, want 1", len(rows))
	}
	return rows[0]
}

// childReports counts the conversation's message_parent calls and returns
// its warnings.
func childReports(t *testing.T, database *db.DB, conversationID string) (reports int, warnings []string) {
	t.Helper()
	for _, m := range listMessages(t, database, conversationID) {
		switch m.Type {
		case string(db.MessageTypeWarning):
			warnings = append(warnings, derefString(m.UserData))
		case string(db.MessageTypeAgent):
			msg, err := convertToLLMMessage(m)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range msg.Content {
				if c.Type == llm.ContentTypeToolUse && c.ToolName == "message_parent" {
					reports++
				}
			}
		}
	}
	return reports, warnings
}

func testBackgroundJob(t *testing.T, conversationID string) claudetool.BackgroundJob {
	dir := t.TempDir()
	return claudetool.BackgroundJob{
		ID:             "job1",
		ConversationID: conversationID,
		Command:        "make test",
		LogPath:        filepath.Join(dir, "job1.log"),
		ExitPath:       filepath.Join(dir, "job1.exit"),
		StartedAt:      time.Now(),
	}
}

func backgroundJobNotice(job claudetool.BackgroundJob) string {
	return `<background_job id="` + job.ID + `">` + "\n" + xmlProvenanceText(job.Outcome().Notice()) + "\n</background_job>"
}

func parentMessage(parent *generated.Conversation, text string) string {
	return `<parent_message conversation_id="` + parent.ConversationID + `" slug="` + derefString(parent.Slug) + `">` +
		"\n" + xmlProvenanceText(text) + "\n</parent_message>"
}

func subagentMessage(child *generated.Conversation, text string) string {
	return `<subagent_message conversation_id="` + child.ConversationID + `" slug="` + derefString(child.Slug) + `">` +
		"\n" + text + "\n</subagent_message>"
}

// subagentErrorNotice is what a parent's model sees when child's turn ends
// with errText.
func subagentErrorNotice(child *generated.Conversation, errText string) string {
	notice := "Subagent quiet-child (" + child.ConversationID + ") stopped before its final report: its turn ended with an error. " +
		"To continue, send it a message with the subagent tool and the same slug.\n\n" + errText
	return `<shelley_subagent_error conversation_id="` + child.ConversationID + "\">\n" + xmlProvenanceText(notice) + "\n</shelley_subagent_error>"
}

// subagentNotices returns the Shelley notices about subagents that
// conversationID was sent or has queued.
func subagentNotices(t *testing.T, database *db.DB, conversationID string) []interruptedSubagentUserData {
	t.Helper()
	var raw [][]byte
	for _, m := range listMessages(t, database, conversationID) {
		if m.UserData != nil {
			raw = append(raw, []byte(*m.UserData))
		}
	}
	queue, err := database.GetQueuedMessages(t.Context(), conversationID)
	if err != nil {
		t.Fatal(err)
	}
	for _, qm := range queue {
		raw = append(raw, qm.UserData)
	}
	var notices []interruptedSubagentUserData
	for _, r := range raw {
		var data interruptedSubagentUserData
		if json.Unmarshal(r, &data) == nil && data.ChildID != "" {
			notices = append(notices, data)
		}
	}
	return notices
}

// subagentTexts returns what the conversation's subagents told it, in order.
func subagentTexts(t *testing.T, database *db.DB, conversationID string) []string {
	t.Helper()
	var texts []string
	for _, m := range listMessages(t, database, conversationID) {
		if m.Type != string(db.MessageTypeUser) || m.UserData == nil {
			continue
		}
		if data, ok, err := parseSenderMessageUserData([]byte(*m.UserData)); err == nil && ok {
			texts = append(texts, data.Text)
		}
	}
	return texts
}

// Cleanup must never evict a conversation manager whose agent is mid-turn
// (agentWorking=true). Tool calls — e.g. a shell command that runs
// for many minutes — do not Touch the manager, so lastActivity goes
// stale even though the conversation is very much alive. Evicting it tears
// down the loop context mid-flight (cancelling in-flight tool calls and LLM
// requests) and orphans the turn.
func TestCleanupSkipsWorkingConversations(t *testing.T) {
	t.Parallel()
	server, database, _ := newTestServer(t)
	ctx := t.Context()

	mkStale := func(working bool) (string, *ConversationManager) {
		conv, err := database.CreateConversation(ctx, nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatalf("create conversation: %v", err)
		}
		mgr, err := server.getOrCreateConversationManager(ctx, conv.ConversationID, "")
		if err != nil {
			t.Fatalf("get manager: %v", err)
		}
		if working {
			mgr.SetAgentWorking(true)
		}
		mgr.mu.Lock()
		mgr.lastActivity = time.Now().Add(-time.Hour) // well past the 30-min cutoff
		mgr.mu.Unlock()
		return conv.ConversationID, mgr
	}

	workingID, _ := mkStale(true)
	idleID, _ := mkStale(false)

	server.Cleanup()

	server.mu.Lock()
	_, workingKept := server.activeConversations[workingID]
	_, idleKept := server.activeConversations[idleID]
	server.mu.Unlock()

	if !workingKept {
		t.Fatalf("Cleanup evicted a conversation whose agent is still working")
	}
	if idleKept {
		t.Fatalf("Cleanup kept a stale idle conversation; want evicted")
	}
}

// requestWithText returns the most recent request the predictable service
// received whose messages contain text.
func requestWithText(t *testing.T, ps *predictable.Service, text string) *llm.Request {
	t.Helper()
	requests := ps.GetRecentRequests()
	for i := len(requests) - 1; i >= 0; i-- {
		if requestHasText(requests[i], text) {
			return requests[i]
		}
	}
	t.Fatalf("no LLM request contained %q", text)
	return nil
}

// A subagent whose manager was first loaded by something other than the
// subagent tool (the user opening it, a background job notice, reload after
// eviction) is still a subagent: it cannot spawn subagents, and it can
// message its parent.
func TestSubagentLoadedOutsideSubagentToolKeepsItsRole(t *testing.T) {
	t.Parallel()
	server, database, ps := newTestServer(t)
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := database.CreateSubagentConversation(ctx, "worker", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.getOrCreateConversationManager(ctx, sub.ConversationID, ""); err != nil {
		t.Fatal(err)
	}

	if _, err := NewSubagentRunner(server).RunSubagent(ctx, sub.ConversationID, "echo: delegated work", "predictable", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool {
		return countByType(listMessages(t, database, sub.ConversationID), db.MessageTypeAgent) > 0 && !server.IsAgentWorking(sub.ConversationID)
	})
	tools := map[string]bool{}
	for _, tool := range requestWithText(t, ps, "echo: delegated work").Tools {
		tools[tool.Name] = true
	}
	if tools["subagent"] {
		t.Error("subagent was offered the subagent tool")
	}
	if !tools["message_parent"] {
		t.Error("subagent lacks the message_parent tool")
	}
}

// Delegated subagents are told to report with message_parent, and how the
// parent's messages differ from the user's; workers, which lack that tool,
// are not.
func TestSubagentSystemPromptAsksForMessageParent(t *testing.T) {
	t.Parallel()
	server, database, ps := newTestServer(t)
	ctx := t.Context()
	parent, err := database.CreateConversation(ctx, nil, true, nil, strPtr("predictable"), db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := database.CreateSubagentConversation(ctx, "helper", parent.ConversationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker := createWorker(t, database, parent.ConversationID)
	defer stopActiveConversationLoops(server)

	for _, tc := range []struct {
		id, prompt string
		want       bool
	}{
		{sub.ConversationID, "echo: subagent work", true},
		{worker, "echo: worker work", false},
	} {
		if _, err := NewSubagentRunner(server).RunSubagent(ctx, tc.id, tc.prompt, "predictable", ""); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 15*time.Second, func() bool {
			return countByType(listMessages(t, database, tc.id), db.MessageTypeAgent) > 0 && !server.IsAgentWorking(tc.id)
		})
		req := requestWithText(t, ps, tc.prompt)
		if got := requestHasTool(req, "message_parent"); got != tc.want {
			t.Errorf("%s: has message_parent = %v, want %v", tc.prompt, got, tc.want)
		}
		var system strings.Builder
		for _, s := range req.System {
			system.WriteString(s.Text)
		}
		for _, instruction := range []string{"message_parent(end_turn=true)", "<parent_message>"} {
			if got := strings.Contains(system.String(), instruction); got != tc.want {
				t.Errorf("%s: system prompt has %q = %v, want %v:\n%s", tc.prompt, instruction, got, tc.want, system.String())
			}
		}
	}
}

// createWorker creates an internal worker child of parentID (a child whose
// options carry a kind, here transcription) and returns its id.
func createWorker(t *testing.T, database *db.DB, parentID string) string {
	t.Helper()
	worker, err := database.CreateSubagentConversation(t.Context(), "transcription", parentID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateConversationOptions(t.Context(), worker.ConversationID, db.ConversationOptions{Kind: transcriptionKind}); err != nil {
		t.Fatal(err)
	}
	return worker.ConversationID
}
