package claudetool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutputHTMLBackendGating(t *testing.T) {
	dir := t.TempDir()
	htmlPath := filepath.Join(dir, "view.html")
	if err := os.WriteFile(htmlPath, []byte("<p>hi</p>"), 0o644); err != nil {
		t.Fatal(err)
	}

	input, _ := json.Marshal(map[string]any{
		"path":        htmlPath,
		"artifact_id": "demo",
		"backend":     "cat",
	})

	// Disabled initially, then toggled on mid-conversation.
	on := false
	tool := (&OutputHTMLTool{
		WorkingDir:     NewMutableWorkingDir(dir),
		ConversationID: "conv_123",
		Enabled:        func(context.Context) bool { return on },
	}).tool(t.Context())

	if strings.Contains(string(tool.InputSchema), `"backend"`) {
		t.Fatal("disabled tool should not advertise backend in schema")
	}
	if out := tool.Run(t.Context(), input); out.Error == nil {
		t.Fatal("expected error when disabled")
	}

	on = true
	if out := tool.Run(t.Context(), input); out.Error != nil {
		t.Fatalf("expected Run to succeed after flag toggled on, got: %v", out.Error)
	}

	// ToolSet with bash=off must not expose backend even if HTMLViewsEnabled is true.
	ts := NewToolSet(t.Context(), ToolSetConfig{
		WorkingDir:       dir,
		ConversationID:   "conv_123",
		ToolOverrides:    map[string]string{"bash": "off"},
		HTMLViewsEnabled: func(context.Context) bool { return true },
	})
	defer ts.Cleanup()
	for _, tl := range ts.Tools() {
		if tl.Name == outputHTMLName {
			if strings.Contains(string(tl.InputSchema), `"backend"`) {
				t.Fatal("bash=off should not advertise output_html backend")
			}
			if out := tl.Run(t.Context(), input); out.Error == nil {
				t.Fatal("bash=off should reject output_html backend")
			}
		}
	}
}
