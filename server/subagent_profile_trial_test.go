package server

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/claudetool"
	"shelley.exe.dev/db"
	"shelley.exe.dev/llm"
)

func TestProfileSnippet(t *testing.T) {
	for _, cluster := range []string{"界", "e\u0301", "👩🏽‍💻", "🇯🇵"} {
		full := strings.Repeat(cluster, 160)
		if got := profileSnippet("\r\n　" + full + "\u2028second"); got != full {
			t.Errorf("exact limit for %q: %q", cluster, got)
		}
		if got := profileSnippet(full + cluster); got != strings.Repeat(cluster, 159)+"…" {
			t.Errorf("truncation for %q: %q", cluster, got)
		}
	}
}

func TestSubagentReuseRequiresSameParentToolPolicy(t *testing.T) {
	e := newProfileEnv(t)
	held := newHeldLLMService()
	e.srv.llmManager.(*twoModelLLMManager).use(held)
	t.Cleanup(func() { stopActiveConversationLoops(e.srv) })
	ctx := t.Context()
	cwd := t.TempDir()
	parent, err := e.database.CreateConversation(ctx, nil, true, &cwd, nil, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	runner := NewSubagentRunner(e.srv)
	tool := &claudetool.SubagentTool{
		ParentConversationID: parent.ConversationID,
		WorkingDir:           claudetool.NewMutableWorkingDir(cwd),
		Runner:               runner,
	}
	run := tool.Tool().Run
	if out := run(ctx, json.RawMessage(`{"slug":"review","prompt":"first assignment"}`)); out.Error != nil {
		t.Fatal(out.Error)
	}
	held.waitCall(t, parentMessage(parent, "first assignment"))
	children, err := e.database.GetSubagents(ctx, parent.ConversationID)
	if err != nil || len(children) != 1 {
		t.Fatalf("children = %v, err = %v", children, err)
	}
	child := children[0]
	for _, overrides := range []map[string]string{nil, {"message_user": "on"}, {"bash": "on"}} {
		if id, _, _, _, _, err := runner.PrepareSubagent(ctx, "review", parent.ConversationID, cwd, "", false, overrides); err != nil || id != child.ConversationID {
			t.Fatalf("equivalent policy %v should reuse %s, got %s: %v", overrides, child.ConversationID, id, err)
		}
	}
	tool.ToolOverrides = map[string]string{"bash": "off"}
	before := len(listMessages(t, e.database, child.ConversationID))
	if out := run(ctx, json.RawMessage(`{"slug":"review","prompt":"blocked assignment"}`)); out.Error == nil || !strings.Contains(out.Error.Error(), "use a new slug") {
		t.Fatalf("changed policy: got %v, want new-slug error", out.Error)
	}
	if queued, err := e.database.GetQueuedMessages(ctx, child.ConversationID); err != nil || len(queued) != 0 {
		t.Fatalf("rejected assignment changed queue: %v, %v", queued, err)
	}
	if got := len(listMessages(t, e.database, child.ConversationID)); got != before {
		t.Fatalf("rejected assignment changed message count: %d -> %d", before, got)
	}
	if out := run(ctx, json.RawMessage(`{"slug":"review-new","prompt":"new assignment"}`)); out.Error != nil {
		t.Fatal(out.Error)
	}
	if newCall := held.waitCall(t, parentMessage(parent, "new assignment")); requestHasTool(newCall.request, "bash") {
		t.Fatal("new child did not inherit changed policy")
	}
	legacy, err := e.database.CreateSubagentConversation(ctx, "older-child", parent.ConversationID, &cwd)
	if err != nil {
		t.Fatal(err)
	}
	if out := run(ctx, json.RawMessage(`{"slug":"older-child","prompt":"blocked legacy assignment"}`)); out.Error == nil || !strings.Contains(out.Error.Error(), "can use bash, which the parent does not allow; use a new slug") {
		t.Fatalf("legacy child with conflicting policy: got %v, want new-slug error", out.Error)
	}
	tool.ToolOverrides = map[string]string{"read_code": "on"}
	out := run(ctx, json.RawMessage(`{"slug":"older-child","prompt":"allowed legacy assignment"}`))
	if out.Error != nil {
		t.Fatal(out.Error)
	}
	if got := out.Display.(claudetool.SubagentDisplayData).ConversationID; got != legacy.ConversationID {
		t.Fatalf("legacy child was replaced: got %s, want %s", got, legacy.ConversationID)
	}
	if call := held.waitCall(t, parentMessage(parent, "allowed legacy assignment")); requestHasTool(call.request, "read_code") {
		t.Fatal("reusing legacy child granted the parent's extra tool")
	}
}

// Exercise the actual advertised tool and inspect the child's first request,
// not just the stored settings. Profile tool restrictions must never replace
// those of the parent turn that delegated the work.
func TestSubagentProfileSnapshotAndPermissions(t *testing.T) {
	for _, tc := range []struct {
		name        string
		restricted  bool
		explicit    bool
		limited     bool
		defaultOff  bool
		parentOff   bool
		denyCompact bool
		noProfile   bool
	}{
		{name: "ordinary"},
		{name: "restricted profile turn", restricted: true},
		{name: "explicit overrides", explicit: true},
		{name: "restricted child profile", limited: true},
		{name: "default-off profile keeps compaction", defaultOff: true, parentOff: true},
		{name: "parent can deny compaction", defaultOff: true, parentOff: true, denyCompact: true},
		{name: "ordinary delegation without profile", noProfile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newProfileEnv(t)
			e.srv.toolSetConfig.BuildAvailableModels = func(string) []claudetool.AvailableModel {
				return []claudetool.AvailableModel{{Name: "model-a", ID: "model-a"}, {Name: "model-b", ID: "model-b"}}
			}
			held := newHeldLLMService()
			e.srv.llmManager.(*twoModelLLMManager).use(held)
			t.Cleanup(func() { stopActiveConversationLoops(e.srv) })
			profile := "Audit"
			instructions := "AUDIT SNAPSHOT MARKER"
			if tc.limited {
				profile = "ExperimentReviewer"
				instructions = "Read the supplied report. State what was observed, what conclusion that supports, and the most important unanswered question. Tie each conclusion to a specific observation."
			}
			profileBody := map[string]any{"name": profile, "system_prompt": instructions + "\ncwd={{.WorkingDirectory}}"}
			if tc.limited || tc.defaultOff {
				profileBody["tools_default_off"] = true
				if tc.limited {
					profileBody["tool_overrides"] = map[string]string{"compact_in_place": "off"}
				}
			} else {
				profileBody["model"], profileBody["thinking_level"] = "model-b", "high"
			}
			profileJSON, _ := json.Marshal(profileBody)
			e.want(201, "POST", "/api/profiles", string(profileJSON))
			e.want(201, "POST", "/api/profiles", `{"name":"Restricted","tools_default_off":true,"tool_overrides":{"subagent":"on"}}`)
			message := "echo: parent turn"
			if tc.restricted {
				message = "+Restricted echo: parent turn"
			}
			bodyValues := map[string]any{"message": message, "cwd": t.TempDir()}
			if tc.parentOff {
				parentTools := map[string]string{"subagent": "on"}
				if tc.denyCompact {
					parentTools[claudetool.CompactInPlaceName] = "off"
				}
				bodyValues["conversation_options"] = map[string]any{
					"tools_default_off": true,
					"tool_overrides":    parentTools,
				}
			}
			body, _ := json.Marshal(bodyValues)
			var created struct {
				ConversationID string `json:"conversation_id"`
			}
			if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", string(body))), &created); err != nil {
				t.Fatal(err)
			}
			parent, err := e.database.GetConversationByID(t.Context(), created.ConversationID)
			if err != nil {
				t.Fatal(err)
			}
			parentCall := held.waitCall(t, message)
			var tool *llm.Tool
			for _, candidate := range parentCall.request.Tools {
				if candidate.Name == "subagent" {
					tool = candidate
				}
			}
			if tool == nil {
				t.Fatal("parent turn lacks subagent tool")
			}
			entry := "\n" + profile + "\n  - Description: " + profileSnippet(instructions) + "\n  - Tools available: "
			_, listed, ok := strings.Cut(tool.Description, entry)
			if !ok || !strings.Contains(string(tool.InputSchema), `"profile"`) {
				t.Fatalf("profile not advertised: %s %s", tool.Description, tool.InputSchema)
			}
			listed, _, _ = strings.Cut(listed, "\n")
			if out := tool.Run(t.Context(), json.RawMessage(`{"slug":"invalid","prompt":"work","profile":"missing"}`)); out.Error == nil {
				t.Fatal("unknown profile accepted")
			}
			if children, err := e.database.GetSubagents(t.Context(), parent.ConversationID); err != nil || len(children) != 0 {
				t.Fatalf("invalid profile created a child: %+v, %v", children, err)
			}
			reportText := "audit completed"
			if tc.limited {
				reportText = "The Node bridge could spawn a native child but could not read a synthetic host-only file."
			}
			prompt := "message_parent_final: " + reportText
			params := map[string]string{"slug": "review", "prompt": prompt}
			if !tc.noProfile {
				params["profile"] = profile
			}
			if tc.explicit {
				params["model"], params["reasoning"] = "model-a", "low"
			}
			input, _ := json.Marshal(params)
			delegated := tool.Run(t.Context(), input)
			if delegated.Error != nil {
				t.Fatalf("delegate: %v", delegated.Error)
			}
			children, err := e.database.GetSubagents(t.Context(), parent.ConversationID)
			if err != nil || len(children) != 1 {
				t.Fatalf("children=%+v err=%v", children, err)
			}
			child := children[0]
			call := held.waitCall(t, parentMessage(parent, prompt))
			if (!tc.noProfile && !strings.Contains(systemText(call.request), instructions)) || !strings.Contains(systemText(call.request), "message_parent") || !requestHasTool(call.request, "message_parent") {
				t.Fatalf("child lost profile or reporting: %s", systemText(call.request))
			}
			if !tc.noProfile && (strings.Contains(systemText(call.request), "{{.WorkingDirectory}}") || !strings.Contains(systemText(call.request), "cwd="+*parent.Cwd)) {
				t.Fatalf("child profile template not rendered: %s", systemText(call.request))
			}
			if !messagesMention(call.request.Messages, reportText) {
				t.Fatal("child first request lacks supplied evidence")
			}
			if got, want := requestHasTool(call.request, "bash"), !tc.restricted && !tc.limited && !tc.defaultOff; got != want {
				t.Fatalf("child bash=%v, want %v", got, want)
			}
			if tc.limited && len(call.request.Tools) != 1 {
				t.Fatalf("restricted child tools = %v, want only message_parent", call.request.Tools)
			}
			if tc.defaultOff && requestHasTool(call.request, claudetool.CompactInPlaceName) == tc.denyCompact {
				t.Fatalf("default-off profile: compaction should be enabled = %v", !tc.denyCompact)
			}
			if !tc.noProfile {
				var got []string
				for _, requested := range call.request.Tools {
					got = append(got, requested.Name)
				}
				want := strings.Split(listed, ", ")
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Fatalf("advertised child tools %v, child got %v", want, got)
				}
			}
			wantModel, wantThinking := "model-b", llm.ThinkingLevelHigh
			if tc.limited || tc.defaultOff || tc.noProfile {
				wantModel, wantThinking = "model-a", llm.ThinkingLevelDefault
			} else if tc.explicit {
				wantModel, wantThinking = "model-a", llm.ThinkingLevelLow
			}
			if got := delegated.Display.(claudetool.SubagentDisplayData).Model; got != wantModel {
				t.Fatalf("displayed model = %q, want %q", got, wantModel)
			}
			if call.request.ThinkingLevel != wantThinking {
				t.Fatalf("thinking=%v", call.request.ThinkingLevel)
			}
			conv, err := e.database.GetConversationByID(t.Context(), child.ConversationID)
			if err != nil {
				t.Fatal(err)
			}
			if derefString(conv.Model) != wantModel || (!tc.noProfile && !strings.Contains(conv.ConversationOptions, `"subagent_profile":"`+profile+`"`)) || (tc.noProfile && strings.Contains(conv.ConversationOptions, `"subagent_profile"`)) {
				t.Fatalf("child settings: %+v", conv)
			}
			if db.ParseConversationOptions(conv.ConversationOptions).Kind != "" {
				t.Fatalf("profile changed child kind: %s", conv.ConversationOptions)
			}
			e.want(200, "PUT", "/api/profiles/"+profile, `{"model":"model-a","thinking_level":"low","system_prompt":"EDITED MARKER"}`)
			call.Release()
			manager, err := e.srv.getOrCreateConversationManager(t.Context(), child.ConversationID, "")
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-manager.idle():
			case <-time.After(5 * time.Second):
				t.Fatal("child did not finish")
			}
			parentCall.Release()
			report := held.waitCall(t, subagentMessage(&child, reportText))
			releaseAndWaitIdle(t, e.srv, parent.ConversationID, report)
			count := 0
			for _, m := range listMessages(t, e.database, parent.ConversationID) {
				if m.Type == string(db.MessageTypeUser) && m.LlmData != nil && strings.Contains(*m.LlmData, reportText) {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("reports=%d, want 1", count)
			}
			if tc.noProfile {
				return
			}
			e.want(204, "DELETE", "/api/profiles/"+profile, "")
			if tc.limited {
				saved := db.ParseConversationOptions(conv.ConversationOptions).SubagentParentToolPolicy
				overrides := map[string]string{}
				maps.Copy(overrides, saved.Overrides)
				overrides["bash"] = "off"
				id, _, _, _, _, err := NewSubagentRunner(e.srv).PrepareSubagent(t.Context(), "review", parent.ConversationID, *parent.Cwd, "", saved.DefaultOff, overrides)
				if err != nil || id != child.ConversationID {
					t.Fatalf("revoking a tool the child already cannot use should reuse %s, got %s: %v", child.ConversationID, id, err)
				}
			}
			switched, _ := json.Marshal(map[string]string{"slug": "review", "prompt": "switch", "profile": "Restricted"})
			if out := tool.Run(t.Context(), switched); out.Error == nil || !strings.Contains(out.Error.Error(), "profile") {
				t.Fatalf("existing child profile switch: %v", out.Error)
			}
			resume := "message_parent_final: resumed"
			input, _ = json.Marshal(map[string]string{"slug": "review", "prompt": resume})
			reused := tool.Run(t.Context(), input)
			if reused.Error != nil {
				t.Fatalf("resume: %v", reused.Error)
			}
			if display := reused.Display.(claudetool.SubagentDisplayData); display.Profile != profile || display.Model != wantModel {
				t.Fatalf("resumed dispatch metadata = %+v, want profile %q and model %q", display, profile, wantModel)
			}
			resumed := held.waitCall(t, parentMessage(parent, resume))
			if !strings.Contains(systemText(resumed.request), instructions) || resumed.request.ThinkingLevel != wantThinking {
				t.Fatalf("snapshot lost after delete: %s", systemText(resumed.request))
			}
			resumed.Release()
			releaseAndWaitIdle(t, e.srv, parent.ConversationID, held.waitCall(t, subagentMessage(&child, "resumed")))
		})
	}
}
