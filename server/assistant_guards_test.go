package server

import (
	"net/http"
	"strings"
	"testing"

	"shelley.exe.dev/db"
)

// The Assistant can't be moved into a project or run a project's action.
func TestAssistantMutationGuards(t *testing.T) {
	t.Parallel()
	s, _, _ := newTestServer(t)
	assistantID, err := s.ensureAssistant(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	db.AddTestProject(t, s.db, "Docs")
	if response := workspaceAPI(s, "PUT", "/api/conversation/"+assistantID+"/project", `{"project":"Docs"}`); response.Code != http.StatusConflict {
		t.Errorf("Assistant move: %d %s", response.Code, response.Body.String())
	}
	// The Assistant has a directory, but it is not a project's task.
	if err := s.db.UpdateConversationCwd(t.Context(), assistantID, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if response := workspaceAPI(s, "POST", "/api/conversation/"+assistantID+"/actions/release", ""); response.Code != http.StatusConflict {
		t.Errorf("Assistant action: %d %s", response.Code, response.Body.String())
	}
}

// The Assistant gets no project prompt; a project's conversation gets its
// own project's instructions only.
func TestWorkspaceInstructions(t *testing.T) {
	t.Parallel()
	s, database, _ := newTestServer(t)
	assistantID, err := s.ensureAssistant(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	if prompt, err := s.workspaceInstructions(t.Context(), assistantID); err != nil || prompt != "" {
		t.Fatalf("Assistant instructions: %v %q", err, prompt)
	}
	for _, name := range []string{"Documentation", "Other"} {
		if _, err := database.CreateProject(t.Context(), db.Project{Name: name, Instructions: name + " guides."}, ""); err != nil {
			t.Fatal(err)
		}
	}
	conv, err := database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{Profile: "Documentation"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.workspaceInstructions(t.Context(), conv.ConversationID)
	if err != nil || !strings.HasPrefix(task, "<project_instructions>\nDocumentation guides.") || strings.Contains(task, "Other") {
		t.Fatalf("project instructions: %v %q", err, task)
	}
}
