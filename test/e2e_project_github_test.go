package test

import (
	"net/http"
	"testing"
)

// Ported from ui/e2e/project-github.spec.ts, which ran on a Pixel 5. The
// test mocks this server's exe.dev API.

// projectGithubMock mocks the server's exe.dev endpoints: one exe-dev
// integration, full-exe, and the host's repository acme/host.
func (s *shelley) projectGithubMock() {
	s.route("/api/exe-dev-integrations", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"integrations": []string{"full-exe"}, "default": "full-exe"})
	})
	s.route("/api/github-repos", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"repos":       []any{map[string]any{"integration": "host-gh", "repository": "acme/host", "team": true}},
			"connect_url": "https://exe.dev/integrations/add?service=github",
		})
	})
}

// projectGithubEditor is how the tests reach and name the project editor.
const projectGithubEditor = `"The editor" is {"role": "region", "name": "Edit project", "exact": true}, the element section[aria-label='Edit project']; things "in the editor" are scoped to it (a selector after "section[aria-label='Edit project'] ", or {"within": {"selector": "section[aria-label='Edit project']"}, ...} for a role). To "open the editor of P": click "section[aria-label='P'] a.project-select", then click {"within": {"selector": "[data-testid='project-view']", "role": "navigation"}, "role": "button", "name": "Settings", "exact": true}. `

func TestE2EProjectGithubEditorSections(t *testing.T) {
	e2e(t, useful(0), `the project editor offers the host's repositories. Project {{NAME}} exists. The test mocks the server's exe.dev endpoints: the host's repositories are acme/host. `+projectGithubEditor+drawerDirect+drawerSteps+`1. Navigate to /. 2. Click the button "Open conversations", then the button "View options", then {"selector": ".group-by-menu-item", "has_text": "Project", "exact": true}. 3. Open the editor of {{NAME}}. 4. The texts of "section[aria-label='Edit project'] .project-section-heading h3" are exactly ["Repositories", "Conversations run on", "Commit identity", "Actions", "Position in the sidebar"]. 5. {"selector": "section[aria-label='Edit project'] .project-choice", "has_text": "acme/host"} is visible.`, func(s *shelley) {
		s.projectGithubNew()
		s.projectGithubMock()
	})
}

// projectGithubNew makes the project the spec's newProject did, with no
// directory, and returns its name.
func (s *shelley) projectGithubNew() string {
	const name = "GitHub 4f2a9c1e"
	s.shelleyAPI("POST", "/api/projects", map[string]any{"name": name, "instructions": "", "cwd": ""}, nil)
	s.v("NAME", name)
	return name
}

// projectGithubProject returns field of project name in /api/workspace,
// as JSON.
func (s *shelley) projectGithubProject(name, field string) string {
	var w struct {
		Projects []map[string]any `json:"projects"`
	}
	s.shelleyAPI("GET", "/api/workspace", nil, &w)
	for _, p := range w.Projects {
		if p["name"] == name {
			return mustJSON(p[field])
		}
	}
	s.fail("no project %q", name)
	return ""
}

func TestE2EProjectGithubCommitIdentity(t *testing.T) {
	e2e(t, useful(0), `a project's settings give it its own commit identity. Project {{NAME}} exists. The test mocks the server's exe.dev endpoints and the commit identity suggestions (none). Call "commit-identity" returns the saved commit identity of {{NAME}}. `+projectGithubEditor+drawerDirect+drawerSteps+`1. Navigate to /. 2. Click the button "Open conversations", then the button "View options", then {"selector": ".group-by-menu-item", "has_text": "Project", "exact": true}. 3. Open the editor of {{NAME}}. 4. The checkbox data-testid "commit-identity-default" in the editor is checked: eval with expect "true" of String(document.querySelector("section[aria-label='Edit project'] [data-testid='commit-identity-default']").checked). 5. Uncheck it: click it, then the same eval has expect "false". 6. Fill "section[aria-label='Edit project'] [data-testid='commit-identity-name']" with "Grace Hopper" and "section[aria-label='Edit project'] [data-testid='commit-identity-email']" with "grace@example.com". 7. Set the viewport to 1100x1400 (set_viewport, keeping the device's scale, mobile and touch). 8. Click {"role": "button", "name": "Save project"} (page-wide, not exact). 9. {"within": {"selector": "section[aria-label='Edit project']"}, "role": "status"} contains "Saved" (assert_text_contains). 10. Call "commit-identity" with expect '{"email":"grace@example.com","name":"Grace Hopper"}'.`, func(s *shelley) {
		name := s.projectGithubNew()
		s.projectGithubMock()
		s.route("/api/commit-identity/suggestions", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, map[string]any{"names": []string{}, "emails": []any{}, "errors": []string{}})
		})
		s.call("commit-identity", func() string { return s.projectGithubProject(name, "commit_identity") })
	})
}
