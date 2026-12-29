package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"shelley.exe.dev/execfile"

	"shelley.exe.dev/db"
	"shelley.exe.dev/exeenv"
	"shelley.exe.dev/llm"
	"shelley.exe.dev/skills"
)

// TestSystemPromptIncludesCwdGuidanceFiles verifies that AGENTS.md from the working directory
// is included in the generated system prompt.
func TestSystemPromptIncludesCwdGuidanceFiles(t *testing.T) {
	t.Parallel()
	// Create a temp directory to serve as our "context directory"
	tmpDir, err := os.MkdirTemp("", "shelley_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Create an AGENTS.md file in the temp directory
	agentsContent := "TEST_UNIQUE_CONTENT_12345: Always use Go for everything."
	agentsFile := filepath.Join(tmpDir, "AGENTS.md")
	if err := os.WriteFile(agentsFile, []byte(agentsContent), 0o644); err != nil {
		t.Fatalf("failed to write AGENTS.md: %v", err)
	}

	// Generate system prompt for this directory
	prompt, err := GenerateSystemPrompt(tmpDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	// Verify the unique content from AGENTS.md is included in the prompt
	if !strings.Contains(prompt, "TEST_UNIQUE_CONTENT_12345") {
		t.Errorf("system prompt should contain content from AGENTS.md in the working directory")
		t.Logf("AGENTS.md content: %s", agentsContent)
		t.Logf("Generated prompt (first 2000 chars): %s", prompt[:min(len(prompt), 2000)])
	}

	// Verify the file path is mentioned in guidance section
	if !strings.Contains(prompt, agentsFile) {
		t.Errorf("system prompt should reference the AGENTS.md file path")
	}
}

// TestSystemPromptEmptyCwdFallsBackToCurrentDir verifies that an empty workingDir
// causes GenerateSystemPrompt to use the current directory.
func TestSystemPromptEmptyCwdFallsBackToCurrentDir(t *testing.T) {
	t.Parallel()
	// Get current directory for comparison
	currentDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get current directory: %v", err)
	}

	// Generate system prompt with empty workingDir
	prompt, err := GenerateSystemPrompt("")
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	explicit, err := GenerateSystemPrompt(currentDir)
	if err != nil {
		t.Fatal(err)
	}
	if prompt != explicit {
		t.Error("empty cwd should load the same guidance as the current directory")
	}
	if !strings.Contains(prompt, "Initial pwd: "+currentDir+"\n") {
		t.Errorf("system prompt should name the initial directory %q", currentDir)
	}
}

// TestSystemPromptDetectsGitInWorkingDir verifies that the system prompt
// correctly detects a git repo in the specified working directory, not the
// process's cwd. Regression test for https://github.com/boldsoftware/shelley/issues/71
func TestSystemPromptDetectsGitInWorkingDir(t *testing.T) {
	t.Parallel()
	// Create a temp dir with a git repo
	tmpDir, err := os.MkdirTemp("", "shelley_git_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Initialize a git repo in the temp dir. Set explicit author/committer
	// identity so the test does not depend on host git config (CI machines
	// often lack a default user.email and git refuses to auto-detect one).
	gitEnv := append(
		os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e",
	)
	cmd := exec.Command("git", "init")
	cmd.Dir = tmpDir
	cmd.Env = gitEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}
	cmd = exec.Command("git", "commit", "--allow-empty", "--no-verify", "-m", "initial")
	cmd.Dir = tmpDir
	cmd.Env = gitEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}

	// Generate system prompt for the git repo directory
	prompt, err := GenerateSystemPrompt(tmpDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	// The prompt should say "Git root:" not "Not in a git repository"
	if strings.Contains(prompt, "Not in a git repository") {
		t.Errorf("system prompt incorrectly says 'Not in a git repository' for a directory that is a git repo")
	}
	if !strings.Contains(prompt, "Git root:") {
		t.Errorf("system prompt should contain 'Git root:' for a git repo directory")
	}
	if !strings.Contains(prompt, tmpDir) {
		t.Errorf("system prompt should reference the git root directory %s", tmpDir)
	}
}

// TestSystemPromptIncludesSkillsFromAnyWorkingDir verifies that user-level
// skills (e.g. from ~/.config/agents/skills) appear in the system prompt
// regardless of the conversation's working directory.
// Regression test for https://github.com/boldsoftware/shelley/issues/83
func TestSystemPromptIncludesSkillsFromAnyWorkingDir(t *testing.T) {
	// Create a fake home with a skill
	tmpHome := t.TempDir()
	skillDir := filepath.Join(tmpHome, ".config", "agents", "skills", "test-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: test-skill\ndescription: A test skill for issue 83.\n---\nInstructions.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)

	// Generate system prompt from a directory completely unrelated to home
	unrelatedDir := t.TempDir()
	prompt, promptSkills, err := generateSystemPrompt(unrelatedDir)
	if err != nil {
		t.Fatalf("generateSystemPrompt failed: %v", err)
	}

	if !strings.Contains(prompt, "test-skill") {
		t.Error("system prompt should contain skill 'test-skill' even when working dir is unrelated to home")
	}
	if !strings.Contains(prompt, "A test skill for issue 83.") {
		t.Error("system prompt should contain the skill description")
	}

	var foundPath string
	for _, skill := range promptSkills {
		if skill.Name == "test-skill" {
			foundPath = skill.Path
			break
		}
	}
	wantPath := filepath.Join(skillDir, "SKILL.md")
	if foundPath != wantPath {
		t.Errorf("test-skill path = %q, want %q", foundPath, wantPath)
	}
}

func TestSystemPromptIncludesUserEmail(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// Without email, no email line in prompt
	prompt, err := GenerateSystemPrompt(tmpDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}
	if strings.Contains(prompt, "exe.dev email") {
		t.Error("system prompt should not mention email when none is provided")
	}

	// With email, it should appear
	prompt, err = GenerateSystemPrompt(tmpDir, WithUserEmail("alice@example.com"))
	if err != nil {
		t.Fatalf("GenerateSystemPrompt with email failed: %v", err)
	}
	if !strings.Contains(prompt, "alice@example.com") {
		t.Error("system prompt should contain the user email when provided")
	}
}

func TestSystemPromptExplainsSandboxDownloadLinks(t *testing.T) {
	t.Parallel()
	prompt, err := GenerateSystemPrompt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "](sandbox:/") {
		t.Error("system prompt should explain sandbox: download links")
	}
}

func TestSystemPromptReadCodeGuidance(t *testing.T) {
	t.Parallel()
	for _, generate := range []func(string) (string, error){
		func(dir string) (string, error) { return GenerateSystemPrompt(dir) },
		func(dir string) (string, error) { return GenerateSubagentSystemPrompt(dir, "parent") },
	} {
		prompt, err := generate(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"When the `read_code` tool is available", "Batch independent searches and reads", "Use the normal patch tool"} {
			if !strings.Contains(prompt, text) {
				t.Errorf("missing read_code guidance %q", text)
			}
		}
	}
}

// TestSystemPromptDeduplicatesIdenticalGuidanceFiles verifies that when multiple
// user-level AGENTS.md files have identical content (or are symlinks to the same
// file), only one copy appears in the system prompt.
func TestSystemPromptDeduplicatesIdenticalGuidanceFiles(t *testing.T) {
	// Create a fake home with three AGENTS.md locations containing the same content
	tmpHome := t.TempDir()

	configShelley := filepath.Join(tmpHome, ".config", "shelley")
	dotAgents := filepath.Join(tmpHome, ".agents")
	dotShelley := filepath.Join(tmpHome, ".shelley")
	if err := os.MkdirAll(configShelley, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dotAgents, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dotShelley, 0o755); err != nil {
		t.Fatal(err)
	}

	agentsContent := "DEDUP_TEST_MARKER: identical content in all locations"
	if err := os.WriteFile(filepath.Join(configShelley, "AGENTS.md"), []byte(agentsContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotAgents, "AGENTS.md"), []byte(agentsContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotShelley, "AGENTS.md"), []byte(agentsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)

	unrelatedDir := t.TempDir()
	prompt, err := GenerateSystemPrompt(unrelatedDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	// The marker should appear exactly once
	count := strings.Count(prompt, "DEDUP_TEST_MARKER")
	if count != 1 {
		t.Errorf("expected DEDUP_TEST_MARKER to appear exactly 1 time, got %d", count)
	}
}

// TestSystemPromptDeduplicatesSymlinkedGuidanceFiles verifies that symlinked
// AGENTS.md files are deduplicated by resolved path.
func TestSystemPromptDeduplicatesSymlinkedGuidanceFiles(t *testing.T) {
	tmpHome := t.TempDir()

	configShelley := filepath.Join(tmpHome, ".config", "shelley")
	dotShelley := filepath.Join(tmpHome, ".shelley")
	if err := os.MkdirAll(configShelley, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dotShelley, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write the canonical file
	agentsContent := "SYMLINK_DEDUP_MARKER: the one true agents file"
	canonicalPath := filepath.Join(dotShelley, "AGENTS.md")
	if err := os.WriteFile(canonicalPath, []byte(agentsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink the other location to the canonical file
	symlinkPath := filepath.Join(configShelley, "AGENTS.md")
	if err := os.Symlink(canonicalPath, symlinkPath); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)

	unrelatedDir := t.TempDir()
	prompt, err := GenerateSystemPrompt(unrelatedDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	// The marker should appear exactly once
	count := strings.Count(prompt, "SYMLINK_DEDUP_MARKER")
	if count != 1 {
		t.Errorf("expected SYMLINK_DEDUP_MARKER to appear exactly 1 time, got %d", count)
	}
}

// TestSystemPromptIncludesDotAgentsAgentsMd verifies that a user-level
// AGENTS.md in ~/.agents/ is injected into the system prompt.
func TestSystemPromptIncludesDotAgentsAgentsMd(t *testing.T) {
	tmpHome := t.TempDir()

	dotAgents := filepath.Join(tmpHome, ".agents")
	if err := os.MkdirAll(dotAgents, 0o755); err != nil {
		t.Fatal(err)
	}
	agentsContent := "DOT_AGENTS_MARKER: instructions from ~/.agents"
	if err := os.WriteFile(filepath.Join(dotAgents, "AGENTS.md"), []byte(agentsContent), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", tmpHome)

	unrelatedDir := t.TempDir()
	prompt, err := GenerateSystemPrompt(unrelatedDir)
	if err != nil {
		t.Fatalf("GenerateSystemPrompt failed: %v", err)
	}

	if !strings.Contains(prompt, agentsContent) {
		t.Errorf("system prompt should contain content from ~/.agents/AGENTS.md")
	}
}

func TestRunHookNoHook(t *testing.T) {
	// With no hook file, runHook returns the prompt unchanged.
	t.Setenv("HOME", t.TempDir())
	result, err := runHook("system-prompt", "original prompt")
	if err != nil {
		t.Fatal(err)
	}
	if result != "original prompt" {
		t.Errorf("expected original prompt, got %q", result)
	}
}

func TestRunHookModifiesPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that prepends "HOOKED: " to the first line
	hookPath := filepath.Join(hookDir, "system-prompt")
	script := "#!/bin/sh\nread input\necho \"HOOKED: $input\"\n"
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	result, err := runHook("system-prompt", "hello world")
	if err != nil {
		t.Fatal(err)
	}
	if result != "HOOKED: hello world\n" {
		t.Errorf("expected hooked output, got %q", result)
	}
}

func TestRunHookNonExecutable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook file but make it non-executable
	hookPath := filepath.Join(hookDir, "system-prompt")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho modified"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := runHook("system-prompt", "original")
	if err != nil {
		t.Fatal(err)
	}
	if result != "original" {
		t.Errorf("non-executable hook should be ignored, got %q", result)
	}
}

func TestRunHookFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that exits non-zero
	hookPath := filepath.Join(hookDir, "system-prompt")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := runHook("system-prompt", "original")
	if err == nil {
		t.Fatal("expected error from failing hook")
	}
	if !strings.Contains(err.Error(), "failed") {
		t.Errorf("error should mention failure, got: %v", err)
	}
}

func TestRunHookEmptyOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that outputs nothing
	hookPath := filepath.Join(hookDir, "system-prompt")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := runHook("system-prompt", "original")
	if err == nil {
		t.Fatal("expected error from empty-output hook")
	}
	if !strings.Contains(err.Error(), "empty output") {
		t.Errorf("error should mention empty output, got: %v", err)
	}
}

func TestRunHookInvalidName(t *testing.T) {
	_, err := runHook("../evil", "prompt")
	if err == nil {
		t.Fatal("expected error for path-traversal hook name")
	}
}

func TestRunHookReceivesFullPrompt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that passes stdin through to stdout (cat)
	hookPath := filepath.Join(hookDir, "system-prompt")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	multiline := "line1\nline2\nline3\n"
	result, err := runHook("system-prompt", multiline)
	if err != nil {
		t.Fatal(err)
	}
	if result != multiline {
		t.Errorf("cat hook should pass through input unchanged\ngot:  %q\nwant: %q", result, multiline)
	}
}

func TestRunNewConversationHookNoHook(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "hello",
		Model:  "test-model",
		Cwd:    "/original/dir",
		Readonly: NewConversationReadonly{
			ConversationID: "conv-123",
		},
	})
	if result.Cwd != "/original/dir" {
		t.Errorf("expected /original/dir, got %q", result.Cwd)
	}
	if result.Prompt != "hello" {
		t.Errorf("expected hello, got %q", result.Prompt)
	}
	if result.Model != "test-model" {
		t.Errorf("expected test-model, got %q", result.Model)
	}
}

func TestRunNewConversationHookOverridesCwd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that returns a new cwd
	hookPath := filepath.Join(hookDir, "new-conversation")
	script := `#!/bin/sh
echo '{"cwd": "/new/worktree"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "hello",
		Model:  "test-model",
		Cwd:    "/original/dir",
	})
	if result.Cwd != "/new/worktree" {
		t.Errorf("expected /new/worktree, got %q", result.Cwd)
	}
	if result.Prompt != "hello" {
		t.Errorf("prompt should be unchanged, got %q", result.Prompt)
	}
}

func TestRunNewConversationHookOverridesAllMutableFields(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	hookPath := filepath.Join(hookDir, "new-conversation")
	script := `#!/bin/sh
echo '{"prompt": "modified prompt", "model": "new-model", "cwd": "/new/dir", "slug": "hook-slug"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "original prompt",
		Model:  "original-model",
		Cwd:    "/original/dir",
	})
	if result.Prompt != "modified prompt" {
		t.Errorf("expected modified prompt, got %q", result.Prompt)
	}
	if result.Model != "new-model" {
		t.Errorf("expected new-model, got %q", result.Model)
	}
	if result.Cwd != "/new/dir" {
		t.Errorf("expected /new/dir, got %q", result.Cwd)
	}
	if result.Slug != "hook-slug" {
		t.Errorf("expected hook-slug, got %q", result.Slug)
	}
}

func TestRunNewConversationHookSlugOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	hookPath := filepath.Join(hookDir, "new-conversation")
	script := `#!/bin/sh
echo '{"slug": "my-slug"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "original prompt",
		Model:  "original-model",
		Cwd:    "/original/dir",
	})
	if result.Slug != "my-slug" {
		t.Errorf("expected my-slug, got %q", result.Slug)
	}
	// Other fields should be unchanged.
	if result.Prompt != "original prompt" {
		t.Errorf("expected original prompt, got %q", result.Prompt)
	}
	if result.Model != "original-model" {
		t.Errorf("expected original-model, got %q", result.Model)
	}
	if result.Cwd != "/original/dir" {
		t.Errorf("expected /original/dir, got %q", result.Cwd)
	}
}

func TestRunNewConversationHookEmptyOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that outputs nothing (no-op)
	hookPath := filepath.Join(hookDir, "new-conversation")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "hello",
		Model:  "test-model",
		Cwd:    "/original/dir",
	})
	if result.Cwd != "/original/dir" {
		t.Errorf("expected /original/dir, got %q", result.Cwd)
	}
}

func TestRunNewConversationHookReceivesJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that saves stdin to a file so we can inspect it
	dumpFile := filepath.Join(home, "hook-input.json")
	hookPath := filepath.Join(hookDir, "new-conversation")
	script := "#!/bin/sh\ncat > " + dumpFile + "\n"
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	_, _ = RunNewConversationHook(NewConversationHookInput{
		Prompt: "build me a thing",
		Model:  "claude-sonnet",
		Cwd:    "/home/user/project",
		Readonly: NewConversationReadonly{
			ConversationID: "conv-456",
			IsSubagent:     true,
			ParentID:       "conv-parent",
		},
	})

	// Read and verify the JSON that was passed to the hook
	data, err := os.ReadFile(dumpFile)
	if err != nil {
		t.Fatalf("failed to read hook input: %v", err)
	}

	input := string(data)
	// Mutable fields at top level
	for _, expected := range []string{
		`"prompt":"build me a thing"`,
		`"model":"claude-sonnet"`,
		`"cwd":"/home/user/project"`,
	} {
		if !strings.Contains(input, expected) {
			t.Errorf("hook input missing %q\ngot: %s", expected, input)
		}
	}
	// Readonly fields nested under "readonly"
	for _, expected := range []string{
		`"conversation_id":"conv-456"`,
		`"is_subagent":true`,
		`"parent_id":"conv-parent"`,
	} {
		if !strings.Contains(input, expected) {
			t.Errorf("hook input missing %q\ngot: %s", expected, input)
		}
	}
	// Verify the readonly block exists
	if !strings.Contains(input, `"readonly":{`) {
		t.Errorf("hook input should have a 'readonly' block\ngot: %s", input)
	}
}

func TestRunNewConversationHookFailureReturnsError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	hookPath := filepath.Join(hookDir, "new-conversation")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	result, err := RunNewConversationHook(NewConversationHookInput{
		Prompt: "hello",
		Model:  "my-model",
		Cwd:    "/original/dir",
	})
	if err == nil {
		t.Fatal("expected error from failing hook, got nil")
	}
	// Originals are still returned so the caller can fall back if it wants.
	if result.Cwd != "/original/dir" || result.Prompt != "hello" || result.Model != "my-model" {
		t.Errorf("expected originals returned alongside error, got %+v", result)
	}
}

func TestRunNewConversationHookInvalidJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook that returns invalid JSON
	hookPath := filepath.Join(hookDir, "new-conversation")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\necho 'not json'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	result, err := RunNewConversationHook(NewConversationHookInput{
		Cwd: "/original/dir",
	})
	if err == nil {
		t.Fatal("expected error on invalid JSON, got nil")
	}
	if result.Cwd != "/original/dir" {
		t.Errorf("expected /original/dir alongside error, got %q", result.Cwd)
	}
}

func TestRunNewConversationHookNonExecutable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write a hook file but make it non-executable
	hookPath := filepath.Join(hookDir, "new-conversation")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho modified"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Cwd: "/original/dir",
	})
	if result.Cwd != "/original/dir" {
		t.Errorf("expected /original/dir for non-executable hook, got %q", result.Cwd)
	}
}

func TestRunNewConversationHookPartialOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	hookDir := filepath.Join(home, ".config", "shelley", "hooks")
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Hook only overrides model, leaving prompt and cwd unchanged
	hookPath := filepath.Join(hookDir, "new-conversation")
	script := `#!/bin/sh
echo '{"model": "better-model"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _ := RunNewConversationHook(NewConversationHookInput{
		Prompt: "keep this",
		Model:  "original-model",
		Cwd:    "/keep/this/too",
	})
	if result.Prompt != "keep this" {
		t.Errorf("prompt should be unchanged, got %q", result.Prompt)
	}
	if result.Model != "better-model" {
		t.Errorf("expected better-model, got %q", result.Model)
	}
	if result.Cwd != "/keep/this/too" {
		t.Errorf("cwd should be unchanged, got %q", result.Cwd)
	}
}

// TestSubagentSystemPromptIncludesSkills verifies that skills are included
// in subagent system prompts.
func TestSubagentSystemPromptIncludesSkills(t *testing.T) {
	t.Parallel()
	// Create a temp directory with a .skills directory
	tmpDir, err := os.MkdirTemp("", "shelley_subagent_skills_test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// Initialize a git repo (skills discovery works better in git repos)
	cmd := exec.Command("git", "init")
	cmd.Dir = tmpDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}

	// Create a .skills directory with a test skill
	skillsDir := filepath.Join(tmpDir, ".skills")
	if err = os.Mkdir(skillsDir, 0o755); err != nil {
		t.Fatalf("failed to create .skills dir: %v", err)
	}

	// Create a test skill directory and file
	testSkillDir := filepath.Join(skillsDir, "test-skill")
	if err := os.Mkdir(testSkillDir, 0o755); err != nil {
		t.Fatalf("failed to create test-skill dir: %v", err)
	}

	skillContent := `---
name: test-skill
description: A test skill for verification
---
This is a test skill.
`
	skillFile := filepath.Join(testSkillDir, "SKILL.md")
	if err := os.WriteFile(skillFile, []byte(skillContent), 0o644); err != nil {
		t.Fatalf("failed to write skill file: %v", err)
	}

	// Generate subagent system prompt
	prompt, err := GenerateSubagentSystemPrompt(tmpDir, "parent-conv-id")
	if err != nil {
		t.Fatalf("GenerateSubagentSystemPrompt failed: %v", err)
	}

	// Verify the skills section is present
	if !strings.Contains(prompt, "<skills>") {
		t.Errorf("subagent prompt should contain <skills> section")
		t.Logf("Prompt: %s", prompt)
	}
	if !strings.Contains(prompt, "test-skill") {
		t.Errorf("subagent prompt should contain the test skill name")
		t.Logf("Prompt: %s", prompt)
	}
	if !strings.Contains(prompt, "A test skill for verification") {
		t.Errorf("subagent prompt should contain the test skill description")
	}
}

func TestSubagentSystemPromptIncludesGuidancePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	cwd := filepath.Join(repo, "ui")
	files := []string{
		filepath.Join(home, ".config", "shelley", "AGENTS.md"),
		filepath.Join(repo, "AGENTS.md"),
		filepath.Join(cwd, "CLAUDE.md"),
		filepath.Join(cwd, "e2e", "README.md"),
	}
	outside := []string{
		filepath.Join(parent, "AGENTS.md"),
		filepath.Join(parent, "sibling", "AGENTS.md"),
	}
	for i, path := range append(append([]string{}, files...), outside...) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("GUIDANCE_BODY_"+strconv.Itoa(i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("git", "init", repo)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, output)
	}

	for _, delegated := range []bool{true, false} {
		prompt, _, err := generateSubagentSystemPromptWithIntegrationSkills(cwd, delegated, nil, nil, nil, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.Contains(prompt, path) != delegated {
				t.Errorf("delegated=%t: unexpected guidance path presence: %s\n%s", delegated, path, prompt)
			}
		}
		for _, path := range outside {
			if strings.Contains(prompt, path) {
				t.Errorf("prompt includes guidance outside repository: %s", path)
			}
		}
		if strings.Contains(prompt, "GUIDANCE_BODY_") {
			t.Error("prompt should list guidance paths, not copy their contents")
		}
		if strings.Contains(prompt, filepath.Join(repo, "CLAUDE.md")) {
			t.Error("prompt includes a nonexistent guidance file")
		}
	}
}

func TestSubagentSystemPromptIncludesAncestorGuidanceOutsideRepo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := t.TempDir()
	cwd := filepath.Join(parent, "work")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	guidance := filepath.Join(parent, "AGENTS.md")
	if err := os.WriteFile(guidance, []byte("ANCESTOR_GUIDANCE_BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(parent, "sibling", "CLAUDE.md")
	if err := os.Mkdir(filepath.Dir(sibling), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sibling, []byte("SIBLING_GUIDANCE_BODY"), 0o644); err != nil {
		t.Fatal(err)
	}
	prompt, err := GenerateSubagentSystemPrompt(cwd, "parent")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, guidance) {
		t.Fatalf("prompt is missing ancestor guidance path:\n%s", prompt)
	}
	if strings.Contains(prompt, sibling) || strings.Contains(prompt, "_GUIDANCE_BODY") {
		t.Fatalf("prompt includes sibling guidance or file contents:\n%s", prompt)
	}
}

func TestSubagentSystemPromptWithoutGuidance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	prompt, err := GenerateSubagentSystemPrompt(t.TempDir(), "parent")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(prompt, "Guidance files:") || strings.Contains(prompt, "Subdirectory guidance files") {
		t.Fatalf("prompt lists guidance when no files exist:\n%s", prompt)
	}
}

func TestSubdirGuidanceSummaryScopesDiscovery(t *testing.T) {
	info := &CodebaseInfo{}
	for i := range 11 {
		info.SubdirGuidanceFiles = append(info.SubdirGuidanceFiles, filepath.Join("/repo", strconv.Itoa(i), "AGENTS.md"))
	}
	summary := info.SubdirGuidanceSummary()
	if strings.Count(summary, "AGENTS.md") != 10 || !strings.Contains(summary, "...and more. Use `find` within the repository") {
		t.Fatalf("unexpected guidance summary:\n%s", summary)
	}
	// Adding extra files past the 10-entry cap must not alter the prompt text
	// and bust the system-prompt KV cache on compaction.
	for i := 11; i < 25; i++ {
		info.SubdirGuidanceFiles = append(info.SubdirGuidanceFiles, filepath.Join("/repo", strconv.Itoa(i), "AGENTS.md"))
	}
	if got := info.SubdirGuidanceSummary(); got != summary {
		t.Fatalf("summary changed when extra guidance files were added:\nbefore:\n%s\nafter:\n%s", summary, got)
	}
}

func TestSubagentSystemPromptKeepsStableSkillsFirst(t *testing.T) {
	oldDBPath := DBPath
	DBPath = "/tmp/shelley-test.db"
	t.Cleanup(func() { DBPath = oldDBPath })

	dir := t.TempDir()
	prompt, _, err := generateSubagentSystemPromptWithIntegrationSkills(dir, true, []skills.Skill{{
		Name:        "stable-prefix",
		Description: "Keep reusable guidance first.",
	}}, nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	skillsAt := strings.Index(prompt, "<skills>")
	parentAt := strings.Index(prompt, "<parent_conversation>")
	if skillsAt < 0 || parentAt < 0 || skillsAt > parentAt {
		t.Fatalf("skills are not before dynamic context:\n%s", prompt)
	}
	pwdAt := strings.Index(prompt, "Initial pwd: "+dir+"\n")
	if pwdAt < skillsAt || pwdAt > parentAt {
		t.Fatalf("initial directory is absent or out of order:\n%s", prompt)
	}
	if !strings.Contains(prompt, "conversation_id='$SHELLEY_CONVERSATION_ID'") {
		t.Fatalf("parent lookup does not use the child environment:\n%s", prompt)
	}
}

func TestGenerateSubagentSystemPromptKeepsLiteralParentCompatibility(t *testing.T) {
	oldDBPath := DBPath
	DBPath = "/tmp/shelley-test.db"
	t.Cleanup(func() { DBPath = oldDBPath })

	prompt, err := GenerateSubagentSystemPrompt(t.TempDir(), "parent-conversation")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "conversation_id='parent-conversation'") {
		t.Fatalf("exported helper lost literal parent lookup:\n%s", prompt)
	}
}

func TestNewConversationHookAppliesSlug(t *testing.T) {
	h := NewTestHarness(t)

	// Install the hook into the harness's isolated hooks dir rather than
	// $HOME: newTestServer points hooksDir at a private temp dir so tests
	// never pick up the developer's real ~/.config/shelley/hooks.
	hookPath := filepath.Join(h.server.hooksDir, "new-conversation")
	script := `#!/bin/sh
echo '{"slug": "Hello World!"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	h.NewConversation("first message", "")

	// Read back the conversation; slug should have been applied + sanitized.
	conv, err := h.db.GetConversationByID(t.Context(), h.convID)
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if conv.Slug == nil {
		t.Fatalf("slug not set on conversation")
	}
	if *conv.Slug != "hello-world" {
		t.Errorf("slug = %q, want %q", *conv.Slug, "hello-world")
	}
}

func TestRunEndOfTurnHookNoHook(t *testing.T) {
	// Should be a no-op and not panic.
	_ = RunEndOfTurnHookIn(t.TempDir(), EndOfTurnHookInput{ConversationID: "abc"})
}

func TestRunEndOfTurnHookReceivesJSON(t *testing.T) {
	// Use an explicit per-test hooks dir rather than t.Setenv("HOME"):
	// $HOME is process-wide and other tests in this package fire the
	// end-of-turn hook in background goroutines (via RunEndOfTurnHookIn
	// at end-of-turn in predictable-model conversations). Those would
	// race with this test's hook script and clobber dumpFile.
	hooksDir := t.TempDir()
	dumpFile := filepath.Join(t.TempDir(), "end-of-turn.json")
	hookPath := filepath.Join(hooksDir, "end-of-turn")
	script := "#!/bin/sh\ncat > " + dumpFile + "\n"
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	_ = RunEndOfTurnHookIn(hooksDir, EndOfTurnHookInput{
		Type:            "end_of_turn",
		ConversationID:  "conv-789",
		Hostname:        "phil-dev",
		Model:           "claude-sonnet",
		Slug:            "my-slug",
		ConversationURL: "https://phil-dev.exe.xyz/c/my-slug",
		VMName:          "phil-dev",
		FinalResponse:   "all done",
	})

	data, err := os.ReadFile(dumpFile)
	if err != nil {
		t.Fatalf("failed to read hook input: %v", err)
	}
	input := string(data)
	for _, expected := range []string{
		`"type":"end_of_turn"`,
		`"conversation_id":"conv-789"`,
		`"hostname":"phil-dev"`,
		`"model":"claude-sonnet"`,
		`"slug":"my-slug"`,
		`"conversation_url":"https://phil-dev.exe.xyz/c/my-slug"`,
		`"vm_name":"phil-dev"`,
		`"final_response":"all done"`,
	} {
		if !strings.Contains(input, expected) {
			t.Errorf("hook input missing %q\ngot: %s", expected, input)
		}
	}
}

func TestRunEndOfTurnHookFailureReturnsError(t *testing.T) {
	hooksDir := t.TempDir()
	hookPath := filepath.Join(hooksDir, "end-of-turn")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RunEndOfTurnHookIn(hooksDir, EndOfTurnHookInput{ConversationID: "abc"}); err == nil {
		t.Fatal("expected error from failing hook, got nil")
	}
}

func TestExeDevDefaultPortUsesEnvironmentReflectionURL(t *testing.T) {
	tests := []struct {
		name    string
		scheme  string
		boxHost string
		wantURL string
	}{
		{"production", "https", "exe.xyz", "https://reflection.int.exe.xyz/default_port"},
		{"development", "http", "exe.cloud", "http://reflection.int.exe.cloud/default_port"},
		{"configured HTTPS", "https", "example.test", "https://reflection.int.example.test/default_port"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldClient := exeDevDefaultPortHTTPClient
			t.Cleanup(func() { exeDevDefaultPortHTTPClient = oldClient })

			exeDevDefaultPortHTTPClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != tt.wantURL {
					t.Fatalf("unexpected URL %s", req.URL)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"default_port":8123}`)),
					Header:     make(http.Header),
				}, nil
			})}

			env, err := exeenv.New(tt.scheme, tt.boxHost)
			if err != nil {
				t.Fatal(err)
			}
			if got := exeDevDefaultPortIn(env); got != 8123 {
				t.Fatalf("exeDevDefaultPortIn() = %d, want 8123", got)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRunNewConversationHookReceivesHeaders(t *testing.T) {
	hooksDir := t.TempDir()
	dumpFile := filepath.Join(t.TempDir(), "new-conv.json")
	hookPath := filepath.Join(hooksDir, "new-conversation")
	script := "#!/bin/sh\ncat > " + dumpFile + "\n"
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	_, _ = RunNewConversationHookIn(hooksDir, NewConversationHookInput{
		Prompt: "hello",
		Readonly: NewConversationReadonly{
			ConversationID: "conv-1",
			Headers: [][2]string{
				{"X-Custom", "a"},
				{"X-Custom", "b"},
				{"X-ExeDev-Email", "user@example.com"},
			},
		},
	})

	data, err := os.ReadFile(dumpFile)
	if err != nil {
		t.Fatalf("failed to read hook input: %v", err)
	}
	input := string(data)
	for _, expected := range []string{
		`"headers":`,
		`["X-Custom","a"]`,
		`["X-Custom","b"]`,
		`["X-ExeDev-Email","user@example.com"]`,
	} {
		if !strings.Contains(input, expected) {
			t.Errorf("hook input missing %q\ngot: %s", expected, input)
		}
	}
}

func TestRunChatMessageHookNoHook(t *testing.T) {
	got, _ := RunChatMessageHookIn(t.TempDir(), ChatMessageHookInput{Message: "original"})
	if got != "original" {
		t.Errorf("expected unchanged message, got %q", got)
	}
}

func TestRunChatMessageHookRewrites(t *testing.T) {
	hooksDir := t.TempDir()
	hookPath := filepath.Join(hooksDir, "chat-message")
	script := `#!/bin/sh
echo '{"message": "rewritten"}'`
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	got, _ := RunChatMessageHookIn(hooksDir, ChatMessageHookInput{
		Message:  "original",
		Readonly: ChatMessageReadonly{ConversationID: "c1"},
	})
	if got != "rewritten" {
		t.Errorf("expected rewritten, got %q", got)
	}
}

func TestRunChatMessageHookReceivesContext(t *testing.T) {
	hooksDir := t.TempDir()
	dumpFile := filepath.Join(t.TempDir(), "chat-message.json")
	hookPath := filepath.Join(hooksDir, "chat-message")
	script := "#!/bin/sh\ncat > " + dumpFile + "\n"
	if err := execfile.WriteFile(hookPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	_, _ = RunChatMessageHookIn(hooksDir, ChatMessageHookInput{
		Message: "hello",
		Readonly: ChatMessageReadonly{
			ConversationID: "conv-42",
			Model:          "claude-sonnet",
			ReasoningLevel: "high",
			Queued:         true,
			Headers:        [][2]string{{"X-Hdr", "v"}},
		},
	})

	data, err := os.ReadFile(dumpFile)
	if err != nil {
		t.Fatalf("failed to read hook input: %v", err)
	}
	input := string(data)
	for _, expected := range []string{
		`"message":"hello"`,
		`"conversation_id":"conv-42"`,
		`"model":"claude-sonnet"`,
		`"reasoning_level":"high"`,
		`"queued":true`,
		`["X-Hdr","v"]`,
	} {
		if !strings.Contains(input, expected) {
			t.Errorf("hook input missing %q\ngot: %s", expected, input)
		}
	}
}

func TestRunChatMessageHookInvalidJSONReturnsError(t *testing.T) {
	hooksDir := t.TempDir()
	hookPath := filepath.Join(hooksDir, "chat-message")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\necho 'not json'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := RunChatMessageHookIn(hooksDir, ChatMessageHookInput{Message: "keep"})
	if err == nil {
		t.Fatal("expected error on invalid JSON, got nil")
	}
	if got != "keep" {
		t.Errorf("expected original message returned alongside error, got %q", got)
	}
}

func TestRunChatMessageHookFailureReturnsError(t *testing.T) {
	hooksDir := t.TempDir()
	hookPath := filepath.Join(hooksDir, "chat-message")
	if err := execfile.WriteFile(hookPath, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := RunChatMessageHookIn(hooksDir, ChatMessageHookInput{Message: "keep"})
	if err == nil {
		t.Fatal("expected error from failing hook, got nil")
	}
	if got != "keep" {
		t.Errorf("expected original message returned alongside error, got %q", got)
	}
}

func TestHookHeadersStripsAuthSecrets(t *testing.T) {
	in := http.Header{}
	in.Set("X-ExeDev-Email", "user@example.com")
	in.Add("Cookie", "session=secret")
	in.Add("Set-Cookie", "k=v")
	in.Set("Authorization", "Bearer x")
	in.Set("Proxy-Authorization", "Bearer y")
	in.Set("User-Agent", "curl/8")

	out := HookHeaders(in)
	seen := map[string][]string{}
	for _, p := range out {
		seen[p[0]] = append(seen[p[0]], p[1])
	}
	for _, k := range []string{"Cookie", "Set-Cookie", "Authorization", "Proxy-Authorization"} {
		if _, ok := seen[k]; ok {
			t.Errorf("%s should be stripped: %v", k, out)
		}
	}
	if got := seen["X-Exedev-Email"]; len(got) != 1 || got[0] != "user@example.com" {
		t.Errorf("X-ExeDev-Email missing or wrong: %v", out)
	}
	if got := seen["User-Agent"]; len(got) != 1 || got[0] != "curl/8" {
		t.Errorf("User-Agent missing or wrong: %v", out)
	}
	// Result should be sorted by name.
	for i := 1; i < len(out); i++ {
		if out[i-1][0] > out[i][0] {
			t.Errorf("HookHeaders output not sorted: %v", out)
			break
		}
	}
}

func TestHookHeadersEmptyReturnsNil(t *testing.T) {
	if HookHeaders(nil) != nil {
		t.Errorf("expected nil for nil input")
	}
	onlySecrets := http.Header{}
	onlySecrets.Set("Cookie", "x=y")
	onlySecrets.Set("Authorization", "Bearer z")
	if HookHeaders(onlySecrets) != nil {
		t.Errorf("expected nil when only auth secrets present")
	}
}

func TestIntegrationSkillSnapshotIncludedInTopLevelAndSubagentPrompts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	workingDir := t.TempDir()
	integrationSkills := []skills.Skill{{
		Name:        "remote-release",
		Description: "Check a release from the startup snapshot.",
		Activate:    "curl -fsS https://remote-release.int.example.test/",
		Source:      "https://remote-release.int.example.test/",
	}}

	topLevel, topSkills, err := generateSystemPromptWithIntegrationSkills(workingDir, integrationSkills)
	if err != nil {
		t.Fatal(err)
	}
	subagent, subSkills, err := generateSubagentSystemPromptWithIntegrationSkills(workingDir, true, integrationSkills, nil, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, prompt := range map[string]string{"top-level": topLevel, "subagent": subagent} {
		if !strings.Contains(prompt, "If they're not already in context, read the output of its activation command first.") {
			t.Errorf("%s prompt should explain when to read skill instructions", name)
		}
		if !strings.Contains(prompt, "<name>remote-release</name>") || !strings.Contains(prompt, "<activate>curl -fsS https://remote-release.int.example.test/</activate>") {
			t.Errorf("%s prompt missing integration skill:\n%s", name, prompt)
		}
	}
	if len(topSkills) == 0 || topSkills[0].Name != "remote-release" {
		t.Fatalf("top-level prompt skills = %+v", topSkills)
	}
	if len(subSkills) == 0 || subSkills[0].Name != "remote-release" {
		t.Fatalf("subagent prompt skills = %+v", subSkills)
	}
}

// TestSystemPromptListsMCPServers verifies the registered MCP servers appear
// in the system prompt with their descriptions.
func TestSystemPromptListsMCPServers(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()

	// No servers: no block.
	prompt, _, err := generateSystemPrompt(tmpDir)
	if err != nil {
		t.Fatalf("generateSystemPrompt: %v", err)
	}
	if strings.Contains(prompt, "<mcp_servers>") {
		t.Fatalf("mcp_servers block present with no servers:\n%s", prompt)
	}

	// With servers: names and descriptions listed.
	prompt, _, err = generateSystemPrompt(tmpDir, WithMCPServers([]MCPServerInfo{
		{Name: "linear", Description: "issue tracker"},
		{Name: "bare", Description: ""},
	}))
	if err != nil {
		t.Fatalf("generateSystemPrompt: %v", err)
	}
	for _, want := range []string{"<mcp_servers>", "shelley mcp", "- linear: issue tracker", "- bare\n", "</mcp_servers>"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

// TestSystemPromptListsExeDevIntegrations verifies that new top-level,
// Assistant, and subagent conversations list the attached exe-dev
// integrations, and only when there are some, alongside the MCP
// integrations from the same listing.
func TestSystemPromptListsExeDevIntegrations(t *testing.T) {
	t.Parallel()
	e := newProfileEnv(t)
	env, err := exeenv.New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	var attached []reflectionIntegration
	e.srv.listIntegrations = func(context.Context) (exeenv.Environment, []reflectionIntegration, error) {
		return env, attached, nil
	}
	// prompts starts a Default, an Assistant, and a subagent conversation and
	// returns their system prompts.
	prompts := func() map[string]string {
		out := map[string]string{}
		for _, profile := range []string{"Default", "Assistant"} {
			var created struct {
				ConversationID string `json:"conversation_id"`
			}
			body := e.want(201, "POST", "/api/conversations/new", `{"message":"hello","cwd":"`+t.TempDir()+`","conversation_options":{"profile":"`+profile+`"}}`)
			if err := json.Unmarshal([]byte(body), &created); err != nil {
				t.Fatal(err)
			}
			e.waitTurn(created.ConversationID, 0)
			out[profile] = systemText(e.lastTurnRequest())
		}
		parent, err := e.database.CreateConversation(t.Context(), nil, true, nil, nil, db.ConversationOptions{})
		if err != nil {
			t.Fatal(err)
		}
		child, err := e.database.CreateSubagentConversation(t.Context(), "subagent-"+parent.ConversationID, parent.ConversationID, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.srv.getOrCreateConversationManager(t.Context(), child.ConversationID, ""); err != nil {
			t.Fatal(err)
		}
		msgs := listMessages(t, e.database, child.ConversationID)
		if len(msgs) == 0 || msgs[0].Type != string(db.MessageTypeSystem) || msgs[0].LlmData == nil {
			t.Fatalf("subagent has no system prompt: %+v", msgs)
		}
		var system llm.Message
		if err := json.Unmarshal([]byte(*msgs[0].LlmData), &system); err != nil {
			t.Fatal(err)
		}
		out["subagent"] = system.Content[0].Text
		return out
	}

	attached = []reflectionIntegration{
		{Name: "kagi", Type: "catalog", Attributes: []string{"type:mcp"}},
		{Name: "proxy", Type: "http-proxy"},
	}
	for name, prompt := range prompts() {
		if strings.Contains(prompt, "exe_dev_integrations") {
			t.Fatalf("%s: exe_dev_integrations block with none attached:\n%s", name, prompt)
		}
	}

	attached = append(
		attached,
		reflectionIntegration{Name: "exe-dev", Type: "exe-dev"},
		reflectionIntegration{Name: "ops", Type: "exe-dev", Comment: "ops VMs only"},
		reflectionIntegration{Name: "bug", Type: "bug"},
	)
	for name, prompt := range prompts() {
		// The bug report line is in the <exe_dev> block, for top-level
		// conversations.
		if got, want := strings.Contains(prompt, "https://bug.int.example.test/"), name != "subagent" && isExeDev(); got != want {
			t.Errorf("%s: says where to report bugs: %v, want %v", name, got, want)
		}
		start, end := strings.Index(prompt, "<exe_dev_integrations>\n"), strings.Index(prompt, "</exe_dev_integrations>")
		if start < 0 || end < start {
			t.Fatalf("%s: no exe_dev_integrations block:\n%s", name, prompt)
		}
		block := prompt[start:end]
		for _, want := range []string{"curl <url>/", "- exe-dev: https://exe-dev.int.example.test\n", "- ops: https://ops.int.example.test (ops VMs only)\n"} {
			if !strings.Contains(block, want) {
				t.Fatalf("%s: block missing %q:\n%s", name, want, block)
			}
		}
		if strings.Contains(block, "kagi.int") || strings.Contains(block, "proxy.int") {
			t.Fatalf("%s: block lists other integrations:\n%s", name, block)
		}
		if !strings.Contains(prompt, "- kagi\n</mcp_servers>") {
			t.Fatalf("%s: MCP integration missing:\n%s", name, prompt)
		}
	}

	// The MCP API reads the same listing.
	var servers []mcpServerJSON
	if err := json.Unmarshal([]byte(e.want(200, "GET", "/api/mcp/servers", "")), &servers); err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].Name != "kagi" || servers[0].Integration != "kagi" || servers[0].URL != "https://kagi.int.example.test/mcp" {
		t.Fatalf("MCP servers: %+v", servers)
	}
}

func TestSudoAskURL(t *testing.T) {
	t.Parallel()
	if got := sudoAskURL("https://exe.dev"); got != "https://exe.dev/sudo/ask?q=" {
		t.Errorf("sudoAskURL(prod) = %q", got)
	}
	if got := sudoAskURL(""); got != "" {
		t.Errorf("sudoAskURL(unknown) = %q", got)
	}
}

// The Assistant (sudo) on exe.dev hands out exe.dev/connect/<service> to
// connect a service, and lists the services; off exe.dev, it doesn't.
func TestAssistantPromptConnects(t *testing.T) {
	t.Parallel()
	assistant, err := newProfileEnv(t).srv.getProfile(t.Context(), db.AssistantProfile)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"https://exe.dev/connect/<service>",
		"\n- slack",
		"\n- github",
		"\n- mcp?url=",
		"\n- <handle>: ",
		"https://exe.dev/credits/buy",
	}
	for _, exeDev := range []bool{true, false} {
		got, err := renderSystemPrompt(&SystemPromptData{IsExeDev: exeDev, Hostname: "sudo-fox.exe.xyz", template: assistant.SystemPrompt})
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range want {
			if strings.Contains(got, w) != exeDev {
				t.Errorf("exe.dev %v: has %q: %v:\n%s", exeDev, w, !exeDev, got)
			}
		}
	}
}

// The Assistant with an exe-dev integration (sudo) is the user's exe.dev
// assistant, not Shelley.
func TestAssistantPromptExeDevAccount(t *testing.T) {
	t.Parallel()
	assistant, err := newProfileEnv(t).srv.getProfile(t.Context(), db.AssistantProfile)
	if err != nil {
		t.Fatal(err)
	}
	const identity = "You are sudo, the user's exe.dev assistant"
	for _, tt := range []struct {
		name string
		data SystemPromptData
		want bool
	}{
		{"sudo", SystemPromptData{IsExeDev: true, Hostname: "alice-sudo.exe.xyz", ExeDevIntegrations: []ExeDevIntegrationInfo{{Name: "alice-sudo-exe", URL: "https://alice-sudo-exe.int.exe.xyz"}}}, true},
		{"no exe-dev integration", SystemPromptData{IsExeDev: true, Hostname: "blue-fox.exe.xyz"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tt.data.template = assistant.SystemPrompt
			got, err := renderSystemPrompt(&tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, identity) != tt.want {
				t.Errorf("has %q: %v, want %v:\n%s", identity, !tt.want, tt.want, got)
			}
			// sudo serves nothing at localhost for the user, and starts
			// agents elsewhere.
			if strings.Contains(got, "http://localhost:<port>") == tt.want {
				t.Errorf("has localhost services: %v, want %v:\n%s", tt.want, !tt.want, got)
			}
			if strings.Contains(got, "When you delegate work to agents, prefer to start them on a VM other than this one") != tt.want {
				t.Errorf("prefers other VMs for agents: %v, want %v:\n%s", !tt.want, tt.want, got)
			}
			if strings.Contains(got, "You are Shelley") {
				t.Errorf("calls itself Shelley:\n%s", got)
			}
		})
	}
}

// The default prompt tells an agent on exe.dev to ask sudo for what it
// can't do; nothing else does: not off exe.dev, nor the Assistant (sudo).
func TestSystemPromptAsksSudo(t *testing.T) {
	t.Parallel()
	const ask = "https://exe.dev/sudo/ask?q=<request>"
	assistant, err := newProfileEnv(t).srv.getProfile(t.Context(), db.AssistantProfile)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		data SystemPromptData
		want bool
	}{
		{"exe.dev", SystemPromptData{IsExeDev: true, Hostname: "blue-fox.exe.xyz", SudoAskURL: "https://exe.dev/sudo/ask?q="}, true},
		{"exe.dev, website unknown", SystemPromptData{IsExeDev: true, Hostname: "blue-fox.exe.xyz"}, false},
		{"elsewhere", SystemPromptData{}, false},
		{"the Assistant", SystemPromptData{IsExeDev: true, Hostname: "blue-fox.exe.xyz", SudoAskURL: "https://exe.dev/sudo/ask?q=", template: assistant.SystemPrompt}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := renderSystemPrompt(&tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(got, ask) != tt.want || strings.Contains(got, "/sudo/ask") != tt.want {
				t.Errorf("asks sudo: %v, want %v:\n%s", !tt.want, tt.want, got)
			}
		})
	}
}

// TestSystemPromptBugReport: with a bug integration attached, the
// built-in and Assistant prompts on exe.dev say where to report bugs, in
// one line and nothing else; without one, they say nothing about it.
func TestSystemPromptBugReport(t *testing.T) {
	t.Parallel()
	assistant, err := newProfileEnv(t).srv.getProfile(t.Context(), db.AssistantProfile)
	if err != nil {
		t.Fatal(err)
	}
	const line = "To report an exe.dev or Shelley bug or feature request (e.g. something that blocked you or forced a workaround), POST it as plain text, at most 1KB, to https://bugs.int.exe.xyz/. Never include secrets or private information.\n"
	for name, tmpl := range map[string]string{"built-in": "", "Assistant": assistant.SystemPrompt} {
		t.Run(name, func(t *testing.T) {
			render := func(c IntegrationCapabilities) string {
				got, err := renderSystemPrompt(&SystemPromptData{IsExeDev: true, Hostname: "blue-fox.exe.xyz", Integrations: c, template: tmpl})
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			without := render(IntegrationCapabilities{})
			if strings.Contains(without, "bug") {
				t.Errorf("mentions bugs with no bug integration:\n%s", without)
			}
			with := render(IntegrationCapabilities{BugReportURL: "https://bugs.int.exe.xyz"})
			i := strings.Index(with, line)
			if i < 0 || with[:i]+with[i+len(line):] != without {
				t.Errorf("want the prompt without a bug integration plus %q; got:\n%s", line, with)
			}
		})
	}
}

func TestIntegrationCapabilitiesOf(t *testing.T) {
	t.Parallel()
	env, err := exeenv.New("https", "example.test")
	if err != nil {
		t.Fatal(err)
	}
	none := []reflectionIntegration{{Name: "bug", Type: "http-proxy"}, {Name: "exe-dev", Type: "exe-dev"}}
	if got := integrationCapabilitiesOf(env, none); got != (IntegrationCapabilities{}) {
		t.Errorf("no bug integration: %+v", got)
	}
	some := append(none, reflectionIntegration{Name: "report", Type: "bug"}, reflectionIntegration{Name: "report2", Type: "bug"})
	if got := integrationCapabilitiesOf(env, some).BugReportURL; got != "https://report.int.example.test" {
		t.Errorf("BugReportURL = %q", got)
	}
}
