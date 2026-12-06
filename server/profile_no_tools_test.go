package server

import (
	"encoding/json"
	"testing"

	"shelley.exe.dev/llm"
)

func TestNoToolsPreservesExplicitProfileChoices(t *testing.T) {
	e := newProfileEnv(t)
	e.want(201, "POST", "/api/profiles", `{"name":"Probe","tools_default_off":false,"tool_overrides":{"read_code":"on"}}`)
	start := func(profile string) string {
		t.Helper()
		var c struct {
			ID string `json:"conversation_id"`
		}
		body := e.want(201, "POST", "/api/conversations/new", `{"message":"hello","conversation_options":{"profile":"`+profile+`","disable_all_tools":true}}`)
		if err := json.Unmarshal([]byte(body), &c); err != nil {
			t.Fatal(err)
		}
		e.waitTurn(c.ID, 0)
		return c.ID
	}
	check := func(req *llm.Request, explicit bool) {
		t.Helper()
		if hasTool(req, "bash") || hasTool(req, "compact_in_place") || hasTool(req, "read_code") != explicit {
			t.Fatalf("unexpected tools: bash=%v compact=%v read_code=%v", hasTool(req, "bash"), hasTool(req, "compact_in_place"), hasTool(req, "read_code"))
		}
	}
	follow := start("Probe")
	check(e.lastTurnRequest(), true)
	e.want(200, "PUT", "/api/profiles/Probe", `{"tools_default_off":true}`)
	e.want(200, "PUT", "/api/profiles/Default", `{"tools_default_off":true}`)
	turn := func(id, message string) {
		t.Helper()
		before := len(listMessages(t, e.database, id))
		e.want(202, "POST", "/api/conversation/"+id+"/chat", `{"message":"`+message+`"}`)
		e.waitTurn(id, before)
	}
	turn(follow, "again")
	check(e.lastTurnRequest(), true)
	fresh := start("Probe")
	check(e.lastTurnRequest(), true)
	turn(fresh, "+Probe hello")
	check(e.lastTurnRequest(), true)
	e.want(200, "POST", "/api/conversation/"+fresh+"/settings", `{"profile":"Default"}`)
	turn(fresh, "after switch")
	check(e.lastTurnRequest(), false)
	start("Default")
	check(e.lastTurnRequest(), false)

	var draft struct {
		ID string `json:"conversation_id"`
	}
	body := e.want(201, "POST", "/api/conversations/draft", `{"draft":"hi","conversation_options":{"profile":"Probe","disable_all_tools":true}}`)
	if err := json.Unmarshal([]byte(body), &draft); err != nil {
		t.Fatal(err)
	}
	e.want(202, "POST", "/api/conversation/"+draft.ID+"/chat", `{"message":"hello"}`)
	e.waitTurn(draft.ID, 0)
	check(e.lastTurnRequest(), true)

}
