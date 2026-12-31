package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"shelley.exe.dev/db"
)

// Commit identity: the name and email a conversation's commits are by, a
// default plus an optional override per project (see db.CommitIdentity).
// Nothing invents one: with none set, git's own configuration applies.
// Shelley applies it wherever the agent commits: its commands carry
// GIT_AUTHOR_* and GIT_COMMITTER_* (claudetool.ToolSetConfig.CommandEnv),
// as do actions, and a task's own VM gets it as git's global identity (see
// setUpConversationVM); a shared VM's or SSH host's configuration is left
// alone.

// handleSetCommitIdentity sets the default commit identity, which GET
// /api/workspace shows.
func (s *Server) handleSetCommitIdentity(w http.ResponseWriter, r *http.Request) {
	var identity db.CommitIdentity
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	if !decodeStrict(w, r, &identity) {
		return
	}
	if err := s.db.SetDefaultCommitIdentity(r.Context(), identity); err != nil {
		s.workspaceHTTPError(w, err)
		return
	}
	s.notifyWorkspaceChanged()
	identity, err := s.db.DefaultCommitIdentity(r.Context())
	if err != nil {
		s.workspaceHTTPError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, identity)
}

// commitEmailSuggestion is an email address the user may commit as, and
// where it comes from: "exe_dev" (the exe.dev account's).
type commitEmailSuggestion struct {
	Email  string `json:"email"`
	Source string `json:"source"`
}

type commitIdentitySuggestions struct {
	Names  []string                `json:"names"`
	Emails []commitEmailSuggestion `json:"emails"`
	// Errors say which sources couldn't be read; the others still count.
	Errors []string `json:"errors"`
}

// handleCommitIdentitySuggestions serves GET
// /api/commit-identity/suggestions: names and emails to offer as a commit
// identity, from the exe.dev account.
func (s *Server) handleCommitIdentitySuggestions(w http.ResponseWriter, r *http.Request) {
	out := commitIdentitySuggestions{Names: []string{}, Emails: []commitEmailSuggestion{}, Errors: []string{}}
	if email := strings.TrimSpace(r.Header.Get("X-ExeDev-Email")); email != "" {
		out.Emails = append(out.Emails, commitEmailSuggestion{email, "exe_dev"})
	}
	writeJSON(w, http.StatusOK, out)
}

// commitIdentityPrompt tells a project conversation who its commits are by.
func (s *Server) commitIdentityPrompt(ctx context.Context, id string, project *db.Project) (string, error) {
	identity, err := s.db.ConversationCommitIdentity(ctx, id)
	if err != nil {
		return "", err
	}
	if identity.IsZero() {
		return "No commit identity is set, so git's own configuration decides who commits are by. Never invent a name or email for commits: if one matters, ask the user to set the commit identity in the project's settings.\n", nil
	}
	where := "your commands, here and on any VM, get GIT_AUTHOR_NAME, GIT_AUTHOR_EMAIL, GIT_COMMITTER_NAME and GIT_COMMITTER_EMAIL"
	if vm := project.VM; vm != nil && vm.SharedVM == "" {
		where += ", and each task's own VM has it as git's global user.name and user.email"
	}
	return fmt.Sprintf("Commit identity: commits are by %s; %s. Don't override it or change git's configuration for it; the user changes it in the project's settings.\n", identity, where), nil
}
