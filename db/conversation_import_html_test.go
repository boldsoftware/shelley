package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizeImportedHTMLDuplicateFields(t *testing.T) {
	for _, raw := range []string{
		`{"Content":[{"Display":{"backend":{"command":"untrusted"}}}],"Content":[{}]}`,
		`{"Content":[{"Display":{"backend":{"command":"untrusted"}},"Display":{}}]}`,
	} {
		got, err := sanitizeImportedHTML(raw)
		if err != nil || strings.Contains(got, "untrusted") {
			t.Fatalf("sanitizeImportedHTML: %s, %v", got, err)
		}
	}
}

func TestSanitizeImportedHTML(t *testing.T) {
	raw := `{"role":"user","content":[{"type":5,"tool_use_id":"tu1","display":{"type":"iframe","html":"<p>hi</p>","backend":{"id":"b1","command":"echo hi","dir":"/tmp"}}}]}`
	got, err := sanitizeImportedHTML(raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, `"command"`) || strings.Contains(got, `"backend":`) {
		t.Fatalf("backend was not stripped: %s", got)
	}
	var parsed struct {
		Content []struct {
			Display map[string]any `json:"display"`
		} `json:"content"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.Content[0].Display["backend_unavailable"] != true {
		t.Fatalf("expected backend_unavailable=true, got %+v", parsed.Content[0].Display)
	}
	if parsed.Content[0].Display["html"] != "<p>hi</p>" {
		t.Fatalf("expected html preserved, got %+v", parsed.Content[0].Display)
	}
}
