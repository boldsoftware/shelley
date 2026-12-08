package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"shelley.exe.dev/llm"
)

func subagentToolOf(t *testing.T, req *llm.Request) *llm.Tool {
	t.Helper()
	for _, tool := range req.Tools {
		if tool.Name == "subagent" {
			return tool
		}
	}
	t.Fatal("request lacks subagent tool")
	return nil
}

// advertisedTools returns the tools the subagent tool description lists for a profile.
func advertisedTools(t *testing.T, tool *llm.Tool, profile string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(tool.Description, "\n"+profile+"\n")
	if !ok {
		t.Fatalf("profile %s not advertised: %s", profile, tool.Description)
	}
	_, list, ok := strings.Cut(rest, "  - Tools available: ")
	if !ok {
		t.Fatalf("profile %s lists no tools: %s", profile, tool.Description)
	}
	list, _, _ = strings.Cut(list, "\n")
	return strings.Split(list, ", ")
}

func requestToolNames(req *llm.Request) []string {
	var names []string
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// A named subagent gets its saved profile's tools, not the delegating parent's
// permissions, and keeps them when resumed even if the profile or an unrelated
// parent setting later changes.
func TestNamedSubagentUsesSavedProfileTools(t *testing.T) {
	e := newProfileEnv(t)
	held := newHeldLLMService()
	e.srv.llmManager.(*twoModelLLMManager).use(held)
	t.Cleanup(func() { stopActiveConversationLoops(e.srv) })

	e.want(201, "POST", "/api/profiles", `{"name":"Coordinator","tools_default_off":true,"tool_overrides":{"subagent":"on","compact_in_place":"off"}}`)
	e.want(201, "POST", "/api/profiles", `{"name":"RolloutReader","tools_default_off":true,"tool_overrides":{"read_code":"on","compact_in_place":"off"}}`)

	var created struct {
		ConversationID string `json:"conversation_id"`
	}
	body := e.want(201, "POST", "/api/conversations/new", `{"message":"echo: first","cwd":"`+t.TempDir()+`","conversation_options":{"profile":"Coordinator"}}`)
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	parent, err := e.database.GetConversationByID(t.Context(), created.ConversationID)
	if err != nil {
		t.Fatal(err)
	}

	first := held.waitCall(t, "echo: first")
	if got := requestToolNames(first.request); !slices.Equal(got, []string{"subagent"}) {
		t.Fatalf("coordinator tools = %v, want only subagent", got)
	}
	tool := subagentToolOf(t, first.request)
	if !slices.Equal(advertisedTools(t, tool, "RolloutReader"), []string{"read_code", "message_parent"}) {
		t.Fatalf("RolloutReader not advertised with only read_code and message_parent: %s", tool.Description)
	}

	prompt := "message_parent_final: rollout inspected"
	out := tool.Run(t.Context(), json.RawMessage(`{"slug":"rollout","prompt":"`+prompt+`","profile":"RolloutReader"}`))
	if out.Error != nil {
		t.Fatal(out.Error)
	}
	children, err := e.database.GetSubagents(t.Context(), parent.ConversationID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children=%+v err=%v", children, err)
	}
	child := children[0]
	childCall := held.waitCall(t, parentMessage(parent, prompt))
	if got := requestToolNames(childCall.request); !slices.Equal(got, []string{"message_parent", "read_code"}) {
		t.Fatalf("new RolloutReader child tools = %v, want read_code and message_parent", got)
	}
	childCall.Release()
	first.Release()
	report := held.waitCall(t, subagentMessage(&child, "rollout inspected"))
	releaseAndWaitIdle(t, e.srv, parent.ConversationID, report)

	// A different profile for an existing slug is rejected and changes nothing.
	if out := tool.Run(t.Context(), json.RawMessage(`{"slug":"rollout","prompt":"switch","profile":"Coordinator"}`)); out.Error == nil || !strings.Contains(out.Error.Error(), "cannot change") {
		t.Fatalf("profile switch: got %v, want rejection", out.Error)
	}
	if queued, err := e.database.GetQueuedMessages(t.Context(), child.ConversationID); err != nil || len(queued) != 0 {
		t.Fatalf("rejected switch queued work: %v, %v", queued, err)
	}

	// Edit the profile and an unrelated parent setting, then resume in a new turn.
	e.want(200, "PUT", "/api/profiles/RolloutReader", `{"tool_overrides":{"read_code":"off","compact_in_place":"off"}}`)
	e.want(200, "POST", "/api/conversation/"+parent.ConversationID+"/settings", `{"tool_overrides":{"subagent":"on","compact_in_place":"off","browser":"on"}}`)
	turns := len(listMessages(t, e.database, parent.ConversationID))
	e.want(202, "POST", "/api/conversation/"+parent.ConversationID+"/chat", `{"message":"echo: second"}`)
	second := held.waitCall(t, "echo: second")
	if requestHasTool(second.request, "read_code") || requestHasTool(second.request, "bash") {
		t.Fatal("second coordinator turn has child tools")
	}
	resumeTool := subagentToolOf(t, second.request)
	if slices.Contains(advertisedTools(t, resumeTool, "RolloutReader"), "read_code") {
		t.Fatal("edited RolloutReader still advertised with read_code")
	}
	resumePrompt := "resume work"
	out = resumeTool.Run(t.Context(), json.RawMessage(`{"slug":"rollout","prompt":"`+resumePrompt+`"}`))
	if out.Error != nil {
		t.Fatalf("resume without profile: %v", out.Error)
	}
	resumeCall := held.waitCall(t, parentMessage(parent, resumePrompt))
	if got := requestToolNames(resumeCall.request); !slices.Equal(got, []string{"message_parent", "read_code"}) {
		t.Fatalf("resumed child tools = %v, want saved read_code and message_parent", got)
	}
	if again, err := e.database.GetSubagents(t.Context(), parent.ConversationID); err != nil || len(again) != 1 || again[0].ConversationID != child.ConversationID {
		t.Fatalf("resume did not reuse child: %+v, %v", again, err)
	}
	resumeCall.Release()
	second.Release()
	e.waitTurn(parent.ConversationID, turns)
}
