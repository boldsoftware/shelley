package server

import (
	"encoding/json"
	"testing"

	"shelley.exe.dev/db"
)

func TestConversationSettingsPolicyEcho(t *testing.T) {
	t.Parallel()
	e := newProfileEnv(t)
	var created struct {
		ConversationID string `json:"conversation_id"`
	}
	body := e.want(201, "POST", "/api/conversations/new", `{"message":"hello","cwd":`+quoteJSON(t, t.TempDir())+`,"conversation_options":{"tools_default_off":true}}`)
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	e.waitTurn(created.ConversationID, 0)
	path := "/api/conversation/" + created.ConversationID + "/settings"
	get := func() ConversationSettings {
		var st ConversationSettings
		if err := json.Unmarshal([]byte(e.want(200, "GET", path, "")), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if !get().ToolsDefaultOff {
		t.Fatal("chat request policy not applied")
	}
	echo := e.want(200, "GET", path, "")
	e.want(200, "POST", path, echo)
	if !get().ToolsDefaultOff {
		t.Fatal("echo changed policy")
	}
	e.want(200, "POST", path, `{"tools_default_off":false}`)
	if get().ToolsDefaultOff {
		t.Fatal("explicit false not applied")
	}
}

func TestDraftSettingsPolicyOverlay(t *testing.T) {
	stored := storedSettingsChange("", db.ConversationOptions{ToolsDefaultOff: true})
	if stored.ToolsDefaultOff == nil || !*stored.ToolsDefaultOff {
		t.Fatal("draft policy not retained")
	}
	off := false
	merged := stored.overlay(SettingsChange{ToolsDefaultOff: &off})
	if merged.ToolsDefaultOff == nil || *merged.ToolsDefaultOff {
		t.Fatal("explicit false did not override draft")
	}
}

func quoteJSON(t *testing.T, value string) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
