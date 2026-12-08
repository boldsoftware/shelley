package server

import (
	"encoding/json"
	"strings"
	"testing"

	"shelley.exe.dev/db"
)

func TestSubagentCatalogResolvesProfileModels(t *testing.T) {
	e := newProfileEnv(t)
	e.want(201, "POST", "/api/profiles", `{"name":"Search","model":"model-a"}`)
	e.want(201, "POST", "/api/profiles", `{"name":"Inherit"}`)
	ctx := t.Context()
	model := "model-b"
	parent, err := e.database.CreateConversation(ctx, nil, true, nil, &model, db.ConversationOptions{})
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := NewSubagentRunner(e.srv).SubagentProfiles(ctx, parent.ConversationID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, profile := range profiles {
		got[profile.Name] = profile.ModelID
	}
	if got["Search"] != "model-a" || got["Inherit"] != "model-b" {
		t.Fatalf("catalog models = %v, want Search=model-a, Inherit=model-b", got)
	}
}

func TestSubagentProfileCatalogRefreshesBetweenTurns(t *testing.T) {
	e := newProfileEnv(t)
	t.Cleanup(func() { stopActiveConversationLoops(e.srv) })
	var parent struct {
		ConversationID string `json:"conversation_id"`
	}
	body, _ := json.Marshal(map[string]string{"message": "echo: first", "cwd": t.TempDir()})
	if err := json.Unmarshal([]byte(e.want(201, "POST", "/api/conversations/new", string(body))), &parent); err != nil {
		t.Fatal(err)
	}
	id := parent.ConversationID
	e.waitTurn(id, 0)
	manager, err := e.srv.getOrCreateConversationManager(t.Context(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	originalLoop := manager.loop
	manager.mu.Unlock()
	check := func(want, absent string) {
		t.Helper()
		for _, tool := range e.lastTurnRequest().Tools {
			if tool.Name == "subagent" {
				if !strings.Contains(tool.Description, want) || strings.Contains(tool.Description, absent) {
					t.Fatalf("catalog should contain %q and omit %q:\n%s", want, absent, tool.Description)
				}
				return
			}
		}
		t.Fatal("missing subagent tool")
	}
	next := func() {
		t.Helper()
		before := len(listMessages(t, e.database, id))
		e.want(202, "POST", "/api/conversation/"+id+"/chat", `{"message":"echo: next"}`)
		e.waitTurn(id, before)
		manager.mu.Lock()
		sameLoop := originalLoop != nil && manager.loop == originalLoop
		manager.mu.Unlock()
		if !sameLoop {
			t.Fatal("catalog refresh should keep the warm loop")
		}
	}
	check("Available profiles", "LateReviewer")
	e.want(201, "POST", "/api/profiles", `{"name":"LateReviewer","system_prompt":"First preview"}`)
	next()
	check("LateReviewer\n  - Description: First preview", "Edited preview")
	e.want(200, "PUT", "/api/profiles/LateReviewer", `{"system_prompt":"Edited preview"}`)
	next()
	check("LateReviewer\n  - Description: Edited preview", "First preview")
	e.want(204, "DELETE", "/api/profiles/LateReviewer", "")
	next()
	check("Available profiles", "LateReviewer")
}
