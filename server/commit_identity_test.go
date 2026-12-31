package server

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"shelley.exe.dev/db"
)

// The default identity, a project's own, and where tasks get them: their
// commands' environment (bash and actions) and their prompt.
func TestCommitIdentity(t *testing.T) {
	t.Parallel()
	s, database, id, _ := newActionFixture(t, `printf '%s <%s>' "$GIT_AUTHOR_NAME" "$GIT_COMMITTER_EMAIL"`, false)
	prompt := func() string {
		t.Helper()
		prompt, err := conversationPrompt(t, s, id)
		if err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	if got := workspaceResponse[db.Workspace](t, workspaceAPI(s, "GET", "/api/workspace", ""), 200).CommitIdentity; !got.IsZero() {
		t.Fatalf("no identity set: %+v", got)
	}
	if p := prompt(); !strings.Contains(p, "No commit identity is set") || !strings.Contains(p, "Never invent") {
		t.Fatalf("prompt without an identity: %s", p)
	}
	if response := workspaceAPI(s, "PUT", "/api/commit-identity", `{"name":"Ada","email":"ada"}`); response.Code != 400 {
		t.Fatalf("bad email: %d %s", response.Code, response.Body)
	}
	ada := db.CommitIdentity{Name: "Ada Lovelace", Email: "ada@example.com"}
	if got := workspaceResponse[db.CommitIdentity](t, workspaceAPI(s, "PUT", "/api/commit-identity", `{"name":" Ada Lovelace","email":"ada@example.com"}`), 200); got != ada {
		t.Fatalf("set default: %+v", got)
	}
	if got := workspaceResponse[db.Workspace](t, workspaceAPI(s, "GET", "/api/workspace", ""), 200).CommitIdentity; got != ada {
		t.Fatalf("workspace's default identity: %+v", got)
	}
	if p := prompt(); !strings.Contains(p, "commits are by Ada Lovelace <ada@example.com>") {
		t.Fatalf("prompt with the default: %s", p)
	}
	manager, err := s.getOrCreateConversationManager(t.Context(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	env, err := manager.toolSetConfig.CommandEnv(t.Context())
	if err != nil || !slices.Contains(env, "GIT_AUTHOR_NAME=Ada Lovelace") || !slices.Contains(env, "GIT_COMMITTER_EMAIL=ada@example.com") {
		t.Fatalf("bash environment %q %v", env, err)
	}

	// The project's own identity wins, for actions too.
	workspaceResponse[db.Project](t, workspaceAPI(s, "PUT", "/api/projects/Commands",
		`{"name":"Commands","instructions":"","cwd":"","actions":[{"id":"run","label":"Run","command":"printf '%s <%s>' \"$GIT_AUTHOR_NAME\" \"$GIT_COMMITTER_EMAIL\""}],"vm":null,"repos":[],"commit_identity":{"name":"Grace Hopper","email":"grace@example.com"}}`), 200)
	run := workspaceResponse[db.ActionRun](t, workspaceAPI(s, "POST", "/api/conversation/"+id+"/actions/run", ""), 202)
	waitForActions(t, s)
	finished, err := database.GetActionRun(t.Context(), run.ID)
	if err != nil || finished.Output != "Grace Hopper <grace@example.com>" {
		t.Fatalf("action output %q %v", finished.Output, err)
	}
	if p := prompt(); !strings.Contains(p, "commits are by Grace Hopper <grace@example.com>") {
		t.Fatalf("prompt with the project's: %s", p)
	}
}

// Suggestions come from the exe.dev account.
func TestCommitIdentitySuggestions(t *testing.T) {
	t.Parallel()
	s, _, _ := newTestServer(t)
	api := http.NewServeMux()
	s.registerWorkspaceRoutes(api)
	request := httptest.NewRequest("GET", "/api/commit-identity/suggestions", nil)
	request.Header.Set("X-ExeDev-Email", "ADA@example.com")
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, request)
	got := workspaceResponse[commitIdentitySuggestions](t, recorder, 200)
	want := []commitEmailSuggestion{{"ADA@example.com", "exe_dev"}}
	if len(got.Names) != 0 || !slices.Equal(got.Emails, want) || len(got.Errors) != 0 {
		t.Fatalf("suggestions %+v", got)
	}
}
