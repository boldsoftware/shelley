package server

import (
	"encoding/json"
	"testing"

	"shelley.exe.dev/db"
)

func TestResolvePriorityMode(t *testing.T) {
	s, _, _ := newTestServer(t)
	catalog := []ModelInfo{{ID: "priority-capable", Ready: true, SupportsPriority: true}, {ID: "predictable", Ready: true}}
	model, on := "priority-capable", true
	from := ConversationSettings{Settings: Settings{Model: "predictable"}}
	if _, err := s.resolveSettings(t.Context(), from, SettingsChange{Priority: &on}, catalog); err == nil {
		t.Fatal("enabled priority on unsupported model")
	}
	next, err := s.resolveSettings(t.Context(), from, SettingsChange{Model: &model, Priority: &on}, catalog)
	if err != nil || !next.Priority {
		t.Fatalf("enable: priority = %v, err = %v", next.Priority, err)
	}
	var opts db.ConversationOptions
	next.applyTo(&opts)
	if !opts.Priority || storedSettingsChange(model, opts).Priority == nil {
		t.Fatal("priority was not persisted as a conversation option")
	}
	next, err = s.resolveSettings(t.Context(), next, SettingsChange{Model: &from.Model}, catalog)
	if err != nil || next.Priority {
		t.Fatalf("switch to unsupported model: priority = %v, err = %v", next.Priority, err)
	}
}

func TestPriorityModeOffMarker(t *testing.T) {
	from := ConversationSettings{Settings: Settings{Priority: true}}
	marker, regenerate, reload := settingsMarker(db.ConversationOptions{}, from, ConversationSettings{}, nil)
	if marker == nil || marker.PriorityTo == nil || *marker.PriorityTo || regenerate || !reload {
		t.Fatalf("priority change: marker = %+v, regenerate = %v, reload = %v", marker, regenerate, reload)
	}
	var options ChatOptions
	if err := json.Unmarshal([]byte(`{"priority":false}`), &options); err != nil || options.Change.Priority == nil || *options.Change.Priority {
		t.Fatalf("explicit off was not parsed: %+v, %v", options, err)
	}
}
