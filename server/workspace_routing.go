package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"shelley.exe.dev/db"
	"shelley.exe.dev/db/generated"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/slug"
)

// prepareProjectConversation makes a new conversation a member of the project
// named by req.Project, or by the profile it starts from. A project's profile
// is where the conversation's settings come from, and its directory where it
// starts (createProjectConversation checks that the directory exists).
func (s *Server) prepareProjectConversation(w http.ResponseWriter, r *http.Request, req *NewConversationRequest) bool {
	var change SettingsChange
	if req.ConversationOptions != nil {
		change = req.ConversationOptions.Change
	}
	explicit := req.Project != ""
	switch {
	case explicit && change.Profile != nil && *change.Profile != req.Project:
		http.Error(w, "A project conversation's profile is its project's", http.StatusBadRequest)
		return false
	case !explicit && change.Profile != nil:
		req.Project = *change.Profile
	case !explicit && req.Title == "":
		// No profile: the default's, which is never a project's.
		return true
	}
	project, err := s.db.GetProject(r.Context(), req.Project)
	switch {
	case errors.Is(err, sql.ErrNoRows) && explicit:
		http.Error(w, "Project not found", http.StatusNotFound)
		return false
	case errors.Is(err, sql.ErrNoRows) && req.Title != "":
		http.Error(w, "Conversation title requires a project", http.StatusBadRequest)
		return false
	case errors.Is(err, sql.ErrNoRows):
		// An ordinary conversation, in no project.
		req.Project = ""
		return true
	}
	if err != nil {
		s.internalError(w, "Failed to load project", err)
		return false
	}
	req.Title = strings.TrimSpace(req.Title)
	if len(req.Title) > 200 || req.Title != "" && slug.Sanitize(req.Title) == "" {
		http.Error(w, "Conversation title must contain letters or numbers and be at most 200 bytes", http.StatusBadRequest)
		return false
	}
	if req.ConversationOptions == nil {
		req.ConversationOptions = &ChatOptions{}
	}
	req.ConversationOptions.Change.Profile = &project.Name
	// A project supplies the initial directory, not a permanent override:
	// conversations can subsequently use their own worktrees via change_dir. A VM's
	// directory is always the project's: this host's means nothing there.
	if project.Cwd != "" || project.VM != nil {
		req.Cwd = project.Cwd
	}
	return true
}

func (s *Server) nameConversation(ctx context.Context, id, title string) error {
	for attempt := range db.SlugAttempts {
		_, err := s.db.UpdateConversationSlug(ctx, id, db.SlugCandidate(slug.Sanitize(title), attempt), db.NameTitle, "")
		if err == nil {
			return nil
		}
		if !db.IsSlugTaken(err) {
			return err
		}
	}
	return fmt.Errorf("could not allocate a unique conversation title")
}

// createProjectConversation creates a conversation in project name, or in
// none. Until release, requests that would race a project conversation's
// first message are refused (see allowConversationMutation).
// Only the small creation/reservation boundary holds the workspace mutex.
// Hooks may themselves use workspace APIs, so never hold it across user code.
//
// setup creates project name's base VM setup conversation, which runs here
// while the project's VMs have no base.
func (s *Server) createProjectConversation(ctx context.Context, cwd, model *string, opts db.ConversationOptions, name string, setup bool) (*generated.Conversation, func(), error) {
	s.workspace.mu.Lock()
	defer s.workspace.mu.Unlock()
	var project *db.Project
	var vm *db.ProjectVM
	if err := s.projectDeleting(name); err != nil {
		return nil, nil, err
	}
	if name != "" {
		var err error
		project, err = s.db.GetProject(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		if opts.Profile != project.Name {
			return nil, nil, fmt.Errorf("conversation in project %q would have profile %q", project.Name, opts.Profile)
		}
		if project.Cwd != "" && project.VM == nil {
			if err := validateConversationDirectory(project.Cwd); err != nil {
				return nil, nil, err
			}
		}
		if project.Cwd != "" {
			cwd = &project.Cwd
		}
		vm = project.VM
		if vm != nil && vm.NeedsBase() {
			if !setup {
				return nil, nil, baseVMPending(project)
			}
			// The setup conversation runs here and creates the base.
			dir, err := baseVMSetupCwd(project.Cwd)
			if err != nil {
				return nil, nil, err
			}
			cwd, vm = &dir, nil
		}
	}
	if setup && (project == nil || project.VM == nil || !project.VM.NeedsBase()) {
		return nil, nil, fmt.Errorf("%w: project %s no longer needs a base VM set up", db.ErrConflict, name)
	}
	var conversation *generated.Conversation
	var err error
	if setup || vm != nil {
		// Its VM, or its being the setup conversation, is part of it from
		// the start: a VM conversation never runs here.
		conversation, err = s.db.CreateVMProjectConversation(ctx, cwd, model, opts, project, setup)
	} else {
		conversation, err = s.db.CreateConversation(ctx, nil, true, cwd, model, opts)
	}
	if err != nil {
		return nil, nil, err
	}
	if vm != nil {
		// Its cwd is on the VM.
		if _, _, err := s.conversationVMTools(ctx, conversation); err != nil {
			return nil, nil, err
		}
		s.prepareConversationVM(conversation.ConversationID)
	}
	if name != "" {
		if s.workspace.initializing == nil {
			s.workspace.initializing = make(map[string]bool)
		}
		s.workspace.initializing[conversation.ConversationID] = true
		s.notifyWorkspaceChanged()
	}
	release := func() {
		s.workspace.mu.Lock()
		delete(s.workspace.initializing, conversation.ConversationID)
		s.workspace.mu.Unlock()
	}
	return conversation, release, nil
}

func (s *Server) checkConversationRequest(w http.ResponseWriter, r *http.Request, id, operation string) bool {
	s.workspace.mu.Lock()
	defer s.workspace.mu.Unlock()
	return s.allowConversationMutation(w, r, id, operation)
}

// beginConversationMutation is checkConversationRequest for an operation
// that must not overlap an action run (archive, delete, rename, cwd): until
// the returned done is called, actions on id are refused.
func (s *Server) beginConversationMutation(w http.ResponseWriter, r *http.Request, id, operation string) (done func(), ok bool) {
	s.workspace.mu.Lock()
	defer s.workspace.mu.Unlock()
	if !s.allowConversationMutation(w, r, id, operation) {
		return nil, false
	}
	if s.workspace.mutating == nil {
		s.workspace.mutating = make(map[string]int)
	}
	s.workspace.mutating[id]++
	return func() {
		s.workspace.mu.Lock()
		defer s.workspace.mu.Unlock()
		if s.workspace.mutating[id]--; s.workspace.mutating[id] == 0 {
			delete(s.workspace.mutating, id)
		}
	}, true
}

// /exit and exec-based upgrades do not pass through Serve's graceful
// shutdown. Refuse those restarts while a command is running, and fence
// new actions during the response flush/re-exec window.
func (s *Server) prepareRestart(ctx context.Context) error {
	s.workspace.mu.Lock()
	running, err := s.db.HasAnyRunningAction(ctx)
	if err == nil && running {
		err = fmt.Errorf("%w: wait for running actions to finish before restarting Shelley", db.ErrConflict)
	}
	if err != nil {
		s.workspace.mu.Unlock()
		return err
	}
	s.workspace.restarting = true
	s.workspace.mu.Unlock()
	return nil
}

func (s *Server) releaseRestart() {
	s.workspace.mu.Lock()
	s.workspace.restarting = false
	s.workspace.mu.Unlock()
}

// Caller holds workspace.mu, so action start and ordinary mutations
// cannot race past one another's preconditions.
func (s *Server) allowConversationMutation(w http.ResponseWriter, r *http.Request, id, operation string) bool {
	if s.workspace.initializing[id] {
		http.Error(w, "The conversation is starting; wait for its first message to be accepted", http.StatusConflict)
		return false
	}
	running, err := s.db.HasRunningAction(r.Context(), id)
	if err != nil {
		s.internalError(w, "Failed to check running action", err)
		return false
	}
	if running {
		http.Error(w, "An action is running; wait for it to finish before continuing", http.StatusConflict)
		return false
	}
	return true
}

// projectService gives a project conversation's loop, or the Assistant's,
// its workspace instructions; any other conversation's loop gets service
// unchanged.
// Membership is decided when the loop starts, and a move restarts it.
func (s *Server) projectService(conversationID string, service llm.Service) (llm.Service, error) {
	_, err := s.db.GetWorkspaceConversation(context.Background(), conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return service, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load workspace context: %w", err)
	}
	return &workspaceService{Service: service, server: s, conversationID: conversationID}, nil
}

// errActionRunning holds a turn back until the conversation's action
// finishes, which drains its queue.
var errActionRunning = fmt.Errorf("%w: an action is running", db.ErrConflict)

// All model-start paths call this while holding loopLifecycleMu. Action
// reservation uses that same lock, including starts from a late subagent or
// background completion rather than an HTTP chat request. Archiving a conversation
// with a VM deletes the VM, so it (and its subagents) start no turns until
// unarchived; work queued meanwhile waits.
func (cm *ConversationManager) checkProjectTurn(ctx context.Context) error {
	running, err := cm.db.HasRunningAction(ctx, cm.conversationID)
	if err != nil {
		return err
	}
	if running {
		return errActionRunning
	}
	if cm.toolSetConfig.VM == nil {
		return nil
	}
	vm, err := cm.db.GetConversationVM(ctx, cm.conversationID)
	if err != nil {
		return fmt.Errorf("load conversation VM: %w", err)
	}
	if err := conversationVMArchived(vm); err != nil {
		return err
	}
	// Copies a fresh VM after unarchiving, retries a failure, and restarts
	// a stopped SSH master.
	cm.server.prepareConversationVM(cm.conversationID)
	return nil
}

// workspaceService reads workspace instructions at each model request. Project
// edits and newly created projects are immediately available even in the
// long-lived Assistant and survive compaction without stale prompt copies.
// A VM conversation's (or its subagent's) also says where its work happens.
type workspaceService struct {
	llm.Service
	server         *Server
	conversationID string
	vm             bool
}

func (s *workspaceService) instructions(ctx context.Context) (string, error) {
	prompt, err := s.server.workspaceInstructions(ctx, s.conversationID)
	if err != nil || !s.vm {
		return prompt, err
	}
	vm, err := s.server.conversationVMPrompt(ctx, s.conversationID)
	return prompt + vm, err
}

func (s *workspaceService) request(ctx context.Context, request *llm.Request) (*llm.Request, error) {
	prompt, err := s.instructions(ctx)
	if err != nil {
		return nil, err
	}
	if prompt == "" {
		return request, nil
	}
	copyRequest := *request
	copyRequest.System = append(append([]llm.SystemContent(nil), request.System...), llm.SystemContent{
		Type: "text", Text: prompt, Cache: true,
	})
	return &copyRequest, nil
}

func (s *workspaceService) Do(ctx context.Context, request *llm.Request) (*llm.Response, error) {
	next, err := s.request(ctx, request)
	if err != nil {
		return nil, err
	}
	return s.Service.Do(ctx, next)
}

func (s *workspaceService) PatchProfile() string { return llm.PatchProfile(s.Service) }
func (s *workspaceService) SupportsReasoning() bool {
	return llm.SupportsReasoning(s.Service)
}

func (s *workspaceService) SupportedReasoningLevels() []llm.ThinkingLevel {
	return llm.SupportedReasoningLevels(s.Service)
}

func (s *workspaceService) DefaultReasoningLevel() string {
	return llm.ServiceDefaultReasoningLevel(s.Service)
}

func (s *workspaceService) SupportsServerSideWebSearch() bool {
	capability, ok := s.Service.(interface{ SupportsServerSideWebSearch() bool })
	return ok && capability.SupportsServerSideWebSearch()
}
func (s *workspaceService) CacheTTL() time.Duration { return llm.CacheTTL(s.Service) }
func (s *workspaceService) WarmCache(ctx context.Context, request *llm.Request) (llm.Usage, error) {
	next, err := s.request(ctx, request)
	if err != nil {
		return llm.Usage{}, err
	}
	return llm.WarmCache(ctx, s.Service, next)
}

// workspaceInstructions is a project conversation's project prompt: its
// profile plus instructions.
func (s *Server) workspaceInstructions(ctx context.Context, id string) (string, error) {
	metadata, err := s.db.GetWorkspaceConversation(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		// Conversations in no project, internal readers, and subagents.
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load workspace context: %w", err)
	}
	if metadata.IsAssistant {
		return "", nil
	}
	project, err := s.db.GetProject(ctx, metadata.Project)
	if err != nil {
		return "", fmt.Errorf("load project: %w", err)
	}
	var out strings.Builder
	if err := s.writeProjectPrompt(ctx, &out, project, id); err != nil {
		return "", err
	}
	return out.String(), nil
}

// conversationVMPrompt tells a VM conversation (or its subagent) that its work happens on
// the VM, which its bash and patch calls target, while its tools run here.
// It amends what the base system prompt says about this machine and the
// working directory.
func (s *Server) conversationVMPrompt(ctx context.Context, id string) (string, error) {
	vm, err := s.db.GetConversationVM(ctx, id)
	if err != nil {
		return "", fmt.Errorf("load conversation VM: %w", err)
	}
	// Its project's actions run on the VM; one moved out of every project
	// (e.g. by deleting its project) has none.
	var actionList []db.ProjectAction
	metadata, err := s.db.GetWorkspaceConversation(ctx, vm.ConversationID)
	switch {
	case err == nil:
		project, err := s.db.GetProject(ctx, metadata.Project)
		if err != nil {
			return "", fmt.Errorf("load project: %w", err)
		}
		actionList = project.Actions
	case !errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("load conversation of VM %s: %w", vm.Name, err)
	}
	scratch, err := s.vmScratchDir(vm.ConversationID)
	if err != nil {
		return "", err
	}
	dir := vm.Dir
	web := "its HTTPS address, which this prompt gives once the VM is ready"
	if vm.HTTPSURL != "" {
		web = vm.HTTPSURL
	}
	forward := "`ssh -fN -L LOCALPORT:localhost:PORT " + vm.Name + "`"
	browser := fmt.Sprintf("The browser runs on this host. The user reaches the VM's web server on port 8000 at %s, and port PORT at that address with :PORT, behind their exe.dev login, which the browser doesn't have; to browse a VM port, forward it (ssh_target \"localhost\": %s) and open http://localhost:LOCALPORT.", web, forward)
	reach := "While the VM is being created (a minute or two), ssh_target calls wait for it. If it can't be reached, the call's error says why: retry, or report it."
	this, others := "conversation", "conversations"
	where := fmt.Sprintf("its own exe.dev VM %q, a copy of %q", vm.Name, vm.Base)
	if vm.Base == "" && !vm.Shared {
		where = fmt.Sprintf("its own exe.dev VM %q, a new exe.dev VM that started empty: Shelley created %s on it, but clone repositories and install what the work needs yourself", vm.Name, vm.Dir)
	}
	lifecycle := fmt.Sprintf("Archiving this %s deletes the VM, losing anything not pushed or published from it.", this)
	if vm.Shared {
		where = fmt.Sprintf("the exe.dev VM %q, which it SHARES with the project's other %s and with whatever else runs there", vm.Name, others)
		if vm.SSHHost() {
			where = fmt.Sprintf("the machine %q, reached with this host's own SSH configuration, which it SHARES with the project's other %s and with whatever else runs there", vm.Name, others)
			browser = fmt.Sprintf("The browser runs on this host; to browse a port on %s, forward it (ssh_target \"localhost\": %s) and open http://localhost:LOCALPORT.", vm.Name, forward)
			reach = "If it can't be reached, the call's error says why: retry, or report it."
		}
		lifecycle = fmt.Sprintf("Other %s may work on this VM concurrently: work in your own git worktree or directory, don't disturb files, ports, processes, or services you didn't start, and coordinate before changing anything shared. The VM's own Shelley, if any, is a different instance. Archiving this %s leaves the VM and its files as they are.", others, this)
	}
	var actions string
	if len(actionList) > 0 {
		labels := make([]string, len(actionList))
		for i, action := range actionList {
			labels[i] = action.Label
		}
		actions = fmt.Sprintf("\n- The project's actions (%s) run on the VM, in your working directory there, when the user starts one; they can't start during your turn, so to run one yourself, run its command with ssh_target %q.", strings.Join(labels, ", "), vm.Name)
	}
	return fmt.Sprintf(`
<project_vm>
This %[7]s's work happens on %[1]s, in %[3]s. The agent loop and your tools run on the Shelley host, so every bash, patch and change_dir call says which machine with ssh_target. Each machine has its own working directory, which change_dir with its ssh_target moves:
- ssh_target "%[2]s": runs over ssh on %[2]s, in your working directory there, which starts as %[3]s; patch paths are paths on %[2]s. This is the conversation's working directory, the one the user's diff view, file editor and terminal show. Use it for ALL project work: reading and editing files, git, builds, tests, servers, package installs.
- ssh_target "localhost": runs here, on the Shelley host, which runs Shelley itself and keeps its data and other projects' files. Use it only for Shelley's API, copying files to or from %[2]s, and files for read_image, output_html, or message_user, which always read files here. Never do project work here, even where the same path exists on this host.

- Paths in the project instructions are VM paths. Read the repository's AGENTS.md (and similar guidance) on the VM before changing anything: guidance files and skills listed elsewhere in this prompt come from this host.
- Your working directory here starts as %[4]s, this %[7]s's scratch space. To look at or send a VM file, copy it here first (ssh_target "localhost": `+"`scp %[2]s:FILE %[4]s/`"+`), then use read_image, output_html, or a message_user attachment. Image embeds and file links in your messages (![alt](/path), [name](sandbox:/path)) show the user this host's file at that path or, if this host has none, %[2]s's: give VM files by their absolute path on %[2]s. Files the user uploads arrive on this host (paths in their messages); copy them over with `+"`scp FILE %[2]s:DIR/`"+`. ssh, scp and rsync to %[2]s work from this host with no keys or options.
- %[8]s
- Run long commands in bash's background mode, or in tmux on the VM.%[5]s
- %[9]s Never fall back to doing the work on this host.
%[6]s
</project_vm>
`, where, vm.Name, dir, scratch, actions, lifecycle, this, browser, reach), nil
}

// writeProjectPrompt writes a project conversation's project instructions
// into out.
func (s *Server) writeProjectPrompt(ctx context.Context, out *strings.Builder, current *db.Project, id string) error {
	out.WriteString("<project_instructions>\n")
	out.WriteString(current.Instructions)
	out.WriteString("\n</project_instructions>\n")
	for _, repo := range current.Repos {
		if vm := current.VM; vm != nil && !vm.Empty() {
			fmt.Fprintf(out, "Project repository: %s (exe.dev GitHub integration %q; on its VMs at ~/%s).\n", repo.Repository, repo.Integration, repo.Name())
		} else {
			fmt.Fprintf(out, "Project repository: %s (exe.dev GitHub integration %q).\n", repo.Repository, repo.Integration)
		}
	}
	identity, err := s.commitIdentityPrompt(ctx, id, current)
	if err != nil {
		return err
	}
	out.WriteString(identity)
	if current.Cwd == "" {
		out.WriteString("This project has no configured directory. Do not assume the initial working directory is its repository. Discover and configure the correct environment before editing files or running project commands.\n")
	}
	if current.VM != nil && current.VM.SetupConversationID == id {
		setup, err := s.baseVMSetupPrompt(ctx, current)
		if err != nil {
			return err
		}
		out.WriteString(setup)
	}
	return nil
}
