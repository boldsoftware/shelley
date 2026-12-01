package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
)

func TestSubagentResumeAfterToolError(t *testing.T) {
	row := func(typ db.MessageType, msg llm.Message) generated.Message {
		data, err := json.Marshal(msg)
		if err != nil {
			t.Fatal(err)
		}
		return generated.Message{Type: string(typ), LlmData: strPtr(string(data))}
	}
	call := row(db.MessageTypeAgent, llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
		Type: llm.ContentTypeToolUse, ID: "call", ToolName: "bash",
	}}})
	failure := row(db.MessageTypeUser, llm.Message{Role: llm.MessageRoleUser, Content: []llm.Content{{
		Type: llm.ContentTypeToolResult, ToolUseID: "call", ToolError: true,
	}}})
	reply := row(db.MessageTypeAgent, llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{llm.StringContent("I saw the failure.")}})
	if canResumeSubagent([]generated.Message{call, failure}, 0) {
		t.Fatal("resumed before the model saw the failed tool result")
	}
	if !canResumeSubagent([]generated.Message{call, failure, reply}, 0) {
		t.Fatal("a previously handled tool failure blocked resuming")
	}
}

func TestInterruptedSubagentRecovery(t *testing.T) {
	for _, scenario := range []string{"interrupted", "uncertain tool", "interrupted parent", "resume then nudge", "waiting", "background job", "queued work", "malformed queue", "grandchild", "already reported", "stopped", "archived"} {
		t.Run(scenario, func(t *testing.T) {
			server, database, held, parent := newBtwTest(t)
			ctx := t.Context()
			child, err := database.CreateSubagentConversation(ctx, "child", parent.ConversationID, parent.Model)
			if err != nil {
				t.Fatal(err)
			}
			const prompt = "echo: delegated task"
			runner := NewSubagentRunner(server)
			start := func(id, prompt string) {
				t.Helper()
				if _, err := runner.RunSubagent(ctx, id, prompt, "predictable", ""); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "waiting" || scenario == "background job" {
				if err := server.recordBackgroundJob(ctx, testBackgroundJob(t, child.ConversationID)); err != nil {
					t.Fatal(err)
				}
			}
			start(child.ConversationID, prompt)
			first := held.waitCall(t, parentMessage(parent, prompt))
			var grandchildID string
			switch scenario {
			case "uncertain tool", "interrupted parent":
				if scenario == "interrupted parent" {
					if err := database.SetConversationAgentWorking(ctx, parent.ConversationID, true); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := database.CreateMessage(ctx, db.CreateMessageParams{
					ConversationID: child.ConversationID,
					Type:           db.MessageTypeAgent,
					LLMData: llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
						Type: llm.ContentTypeToolUse, ID: "pending", ToolName: "bash", ToolInput: json.RawMessage(`{"command":"echo pending"}`),
					}}},
				}); err != nil {
					t.Fatal(err)
				}
			case "waiting":
				releaseAndWaitIdle(t, server, child.ConversationID, first)
			case "queued work":
				manager, err := server.getOrCreateConversationManager(ctx, child.ConversationID, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := manager.QueueMessage(ctx, "predictable", llm.UserStringMessage("follow-up")); err != nil {
					t.Fatal(err)
				}
			case "malformed queue":
				if err := database.QueriesTx(ctx, func(q *generated.Queries) error {
					return q.UpdateConversationQueuedMessages(ctx, generated.UpdateConversationQueuedMessagesParams{
						ConversationID: child.ConversationID, QueuedMessages: `["not a queued message"]`,
					})
				}); err != nil {
					t.Fatal(err)
				}
				other, err := database.CreateSubagentConversation(ctx, "other", parent.ConversationID, parent.Model)
				if err != nil {
					t.Fatal(err)
				}
				grandchildID = other.ConversationID
				start(grandchildID, "echo: another task")
				held.waitCall(t, parentMessage(parent, "echo: another task"))
			case "grandchild":
				descendant, err := database.CreateSubagentConversation(ctx, "grandchild", child.ConversationID, parent.Model)
				if err != nil {
					t.Fatal(err)
				}
				grandchildID = descendant.ConversationID
				start(grandchildID, prompt)
				held.waitCall(t, parentMessage(child, prompt))
			case "already reported":
				const final = `{"text":"done","end_turn":true}`
				if _, err := database.CreateMessage(ctx, db.CreateMessageParams{
					ConversationID: child.ConversationID,
					Type:           db.MessageTypeAgent,
					LLMData: llm.Message{Role: llm.MessageRoleAssistant, Content: []llm.Content{{
						Type: llm.ContentTypeToolUse, ID: "final", ToolName: "message_parent", ToolInput: json.RawMessage(final),
					}}},
				}); err != nil {
					t.Fatal(err)
				}

			case "stopped":
				rec := httptest.NewRecorder()
				server.handleCancelConversation(rec, httptest.NewRequest(http.MethodPost, "/", nil), parent.ConversationID)
				if rec.Code != http.StatusOK {
					t.Fatalf("stop: %d %s", rec.Code, rec.Body.String())
				}
				// The process-local Stop fence is gone at the next startup.
				server.resumeParentCompletions(parent.ConversationID)
			case "archived":
				if _, err := database.ArchiveConversation(ctx, parent.ConversationID); err != nil {
					t.Fatal(err)
				}
			}
			server.stopAllConversations(ctx)
			recoverStartup := func() {
				t.Helper()
				resumes, err := database.ConsumeResumeAfterUpgrade(ctx, server.recoverInterruptedSubagents)
				if err != nil || len(resumes) != 0 {
					t.Fatalf("ordinary restart: resumes=%v, err=%v", resumes, err)
				}
			}
			wantCount := 0
			if scenario == "uncertain tool" || scenario == "interrupted parent" {
				wantCount = 1
			}
			checkQueue := func(id string, want int) []db.QueuedMessage {
				t.Helper()
				queue, err := database.GetQueuedMessages(ctx, id)
				if err != nil || len(queue) != want {
					t.Fatalf("%s queue=%v err=%v, want %d items", id, queue, err, want)
				}
				return queue
			}
			// Restart twice before draining: no replay and no loss of the
			// notice even when the first recovery ended before delivery.
			for range 2 {
				recoverStartup()
				checkQueue(parent.ConversationID, wantCount)
				if scenario == "interrupted" || scenario == "resume then nudge" {
					checkQueue(child.ConversationID, 1)
				}
				if scenario == "queued work" {
					checkQueue(child.ConversationID, 2)
				}
				if scenario == "grandchild" {
					checkQueue(child.ConversationID, 0)
				}
				if grandchildID != "" {
					checkQueue(grandchildID, 1)
				}
			}
			if scenario == "interrupted parent" {
				if err := database.Queries(ctx, func(q *generated.Queries) error {
					convs, err := q.ListChannelConversationsWithQueuedMessages(ctx)
					for _, conv := range convs {
						if conv.ConversationID == parent.ConversationID {
							t.Fatal("unsafe child notice shouldn't auto-resume interrupted parent")
						}
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return
			}
			const resume = "<shelley_resume_interrupted_turn>\n" + resumeSubagentText + "\n</shelley_resume_interrupted_turn>"
			if scenario == "resume then nudge" {
				server.recoverChannelQueues(ctx)
				held.waitCall(t, resume).Release()
				waitForSubagentNudge(t, server, database, held, parent, child)
				return
			}
			if scenario == "interrupted" || scenario == "queued work" {
				server.recoverChannelQueues(ctx)
				held.waitCall(t, resume)
				server.stopAllConversations(ctx)
				recoverStartup()
				checkQueue(child.ConversationID, 0)
				checkQueue(parent.ConversationID, 1)
			}
			if wantCount == 0 {
				return
			}
			// The queued notice wakes the parent, not the interrupted child.
			text := "Shelley restarted before subagent child (" + child.ConversationID + ") sent a final report. Shelley could not safely continue its turn automatically."
			server.recoverChannelQueues(ctx)
			wrapped := `<shelley_subagent_interrupted conversation_id="` + child.ConversationID + "\">\n" + text + "\n</shelley_subagent_interrupted>"
			releaseAndWaitIdle(t, server, parent.ConversationID, held.waitCall(t, wrapped))
			recoverStartup()
			checkQueue(parent.ConversationID, 0)
			if server.IsAgentWorking(child.ConversationID) || !owesReport(listMessages(t, database, child.ConversationID)) {
				t.Fatal("recovery restarted the child or recorded a child report")
			}
			count := 0
			for _, row := range listMessages(t, database, parent.ConversationID) {
				var notice interruptedSubagentUserData
				if json.Unmarshal([]byte(derefString(row.UserData)), &notice) == nil && notice.ChildID == child.ConversationID {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("parent received %d restart notices, want one", count)
			}
		})
	}
}
