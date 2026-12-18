package claudetool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"shelley.exe.dev/llm"
)

// ExecutableTool is an author-configured program exposed as a tool.
type ExecutableTool struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Hint string `json:"hint,omitempty"`
	Help string `json:"help"`
}

const executableInputSchema = `{"type":"object","properties":{"args":{"type":"array","items":{"type":"string"},"description":"One string per command-line argument; preserve spaces within each argument."},"stdin":{"type":"string","description":"Omit unless the command needs text on standard input."}},"required":["args"],"additionalProperties":false}`

var executableName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ValidateExecutableTools checks definitions before they are stored or used.
func ValidateExecutableTools(defs []ExecutableTool) error {
	seen := make(map[string]bool)
	for _, def := range defs {
		if err := validateExecutableName(def.Name); err != nil {
			return err
		}
		if seen[def.Name] {
			return fmt.Errorf("duplicate executable tool %q", def.Name)
		}
		seen[def.Name] = true
		if err := validateExecutablePath(def.Path); err != nil {
			return err
		}
		if strings.TrimSpace(def.Help) == "" {
			return fmt.Errorf("executable tool %q requires nonempty --help output", def.Name)
		}
	}
	return nil
}

func ReservedExecutableNames() []string {
	names := []string{ApplyPatchName, messageParentName}
	for _, tool := range ToolRegistry {
		names = append(names, tool.Name)
	}
	return names
}

func validateExecutableName(name string) error {
	if !executableName.MatchString(name) {
		return fmt.Errorf("invalid executable tool name %q", name)
	}
	if _, ok := ToolInfoByName(name); ok || name == messageParentName {
		return fmt.Errorf("executable tool %q collides with a built-in tool", name)
	}
	return nil
}

var executableSeparator = regexp.MustCompile(`[^a-z0-9]+`)

// SuggestExecutableName is only used for new registrations, never on refresh.
func SuggestExecutableName(path string, registered []ExecutableTool) string {
	taken := make(map[string]bool, len(registered))
	for _, tool := range registered {
		taken[tool.Name] = true
	}
	free := func(name string) bool {
		return !taken[name] && validateExecutableName(name) == nil
	}
	normalize := func(s string) string {
		s = executableSeparator.ReplaceAllString(strings.ToLower(s), "_")
		return strings.Trim(s[:min(len(s), 64)], "_")
	}
	file := filepath.Base(path)
	ext := filepath.Ext(file)
	switch strings.ToLower(ext) {
	case ".sh", ".bash", ".zsh", ".fish", ".py", ".js", ".mjs", ".cjs", ".ts", ".rb", ".pl", ".php":
		file = strings.TrimSuffix(file, ext)
	}
	base := normalize(file)
	if base == "" {
		base = "tool"
	}
	if free(base) {
		return base
	}
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		parent := normalize(filepath.Base(dir))
		switch parent {
		case "", "bin", "sbin", "tools", "scripts", "usr", "local", "opt", "home":
			continue
		}
		if name := normalize(parent + "_" + base); free(name) {
			return name
		}
		break
	}
	for i := 2; ; i++ {
		suffix := fmt.Sprintf("_%d", i)
		name := strings.TrimRight(base[:min(len(base), 64-len(suffix))], "_") + suffix
		if free(name) {
			return name
		}
	}
}

func validateExecutablePath(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("executable tool path must be absolute")
	}
	return nil
}

// NewExecutableTools compiles definitions into runnable tools. workingDir is
// read at invocation time; nil inherits the server's working directory.
func NewExecutableTools(defs []ExecutableTool, workingDir func() string) ([]*llm.Tool, error) {
	if err := ValidateExecutableTools(defs); err != nil {
		return nil, err
	}
	tools := make([]*llm.Tool, 0, len(defs))
	for _, d := range defs {
		description := d.Help
		if d.Hint != "" {
			description = d.Hint + "\n\n" + description
		}
		tools = append(tools, &llm.Tool{Name: d.Name, Description: description, InputSchema: llm.MustSchema(executableInputSchema), PreserveOptionalFields: true, Run: func(ctx context.Context, input json.RawMessage) llm.ToolOut {
			display := ExecutableToolDisplay{Kind: "executable_tool", Name: d.Name}
			args, stdin, err := parseExecutableInput(input)
			if err != nil {
				return llm.ToolOut{Error: fmt.Errorf("invalid tool input: %w", err), Display: display}
			}
			return runExecutable(ctx, d.Path, args, []byte(stdin), workingDir, display)
		}})
	}
	return tools, nil
}

// ExecutableToolDisplay is the shared display payload for successes and errors.
type ExecutableToolDisplay struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

const executableOutputLimit = 65536

// HelpExecutable captures a program's ordinary help output without registering it.
func HelpExecutable(ctx context.Context, path, name, hint string) (ExecutableTool, error) {
	d := ExecutableTool{Name: name, Path: path, Hint: strings.TrimSpace(hint)}
	if err := validateExecutablePath(d.Path); err != nil {
		return ExecutableTool{}, err
	}
	if err := validateExecutableName(d.Name); err != nil {
		return ExecutableTool{}, err
	}
	var firstErr error
	for _, flag := range []string{"--help", "-h"} {
		help, retry, err := probeExecutableHelp(ctx, path, d.Name, flag)
		if err == nil {
			d.Help = help
			return d, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return ExecutableTool{}, firstErr
}

func probeExecutableHelp(ctx context.Context, path, name, flag string) (help string, retry bool, err error) {
	out := runExecutable(ctx, path, []string{flag}, nil, nil, ExecutableToolDisplay{})
	display := out.Display.(ExecutableToolDisplay)
	help = strings.TrimSpace(display.Stdout + "\n" + display.Stderr)
	if out.Error != nil {
		var exit *exec.ExitError
		if !errors.As(out.Error, &exit) || exit.ExitCode() <= 0 {
			return "", false, out.Error
		}
		if !hasUsageLine(help) {
			return "", true, out.Error
		}
	}
	if help == "" {
		return "", true, fmt.Errorf("executable tool %q requires nonempty --help output", name)
	}
	return help, false, nil
}

func hasUsageLine(help string) bool {
	for line := range strings.Lines(help) {
		if usage, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(line)), "usage:"); ok && strings.TrimSpace(usage) != "" {
			return true
		}
	}
	return false
}

func parseExecutableInput(input json.RawMessage) ([]string, string, error) {
	dec := json.NewDecoder(bytes.NewReader(input))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, "", fmt.Errorf("expected object")
	}
	seen := map[string]bool{}
	var args []string
	var stdin string
	for dec.More() {
		token, err = dec.Token()
		if err != nil {
			return nil, "", err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return nil, "", fmt.Errorf("duplicate or invalid field %q", key)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, "", err
		}
		switch key {
		case "args":
			var elements []json.RawMessage
			if string(raw) == "null" || json.Unmarshal(raw, &elements) != nil {
				return nil, "", fmt.Errorf("args must be an array of strings")
			}
			args = make([]string, len(elements))
			for i, element := range elements {
				if string(element) == "null" || json.Unmarshal(element, &args[i]) != nil {
					return nil, "", fmt.Errorf("args must be an array of strings")
				}
			}
		case "stdin":
			if string(raw) == "null" || json.Unmarshal(raw, &stdin) != nil {
				return nil, "", fmt.Errorf("stdin must be a string")
			}
		default:
			return nil, "", fmt.Errorf("unknown field %q", key)
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, "", fmt.Errorf("expected exactly one object")
	}
	if !seen["args"] {
		return nil, "", fmt.Errorf("args is required")
	}
	return args, stdin, nil
}

type executableOutput struct {
	mu             sync.Mutex
	stdout, stderr bytes.Buffer
	size           int
	overflow       bool
	cancel         context.CancelFunc
}
type executableWriter struct {
	output *executableOutput
	stderr bool
}

func (w executableWriter) Write(p []byte) (int, error) {
	o := w.output
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	remain := executableOutputLimit - o.size
	if len(p) > remain {
		p = p[:remain]
		o.overflow = true
		o.cancel()
	}
	if w.stderr {
		_, _ = o.stderr.Write(p)
	} else {
		_, _ = o.stdout.Write(p)
	}
	o.size += len(p)
	return n, nil
}

var executableEnvAllowlist = []string{
	"HOME", "USER", "LOGNAME",
	"LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR",
	"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME",
}

func executableEnv() []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	for _, key := range executableEnvAllowlist {
		if val := os.Getenv(key); val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func runExecutable(ctx context.Context, path string, args []string, input []byte, workingDir func() string, display ExecutableToolDisplay) llm.ToolOut {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = executableEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	if workingDir != nil {
		cmd.Dir = workingDir()
	}
	cmd.Stdin = bytes.NewReader(input)
	output := &executableOutput{cancel: cancel}
	cmd.Stdout = executableWriter{output: output}
	cmd.Stderr = executableWriter{output: output, stderr: true}
	err := cmd.Run()
	display.Stdout, display.Stderr = output.stdout.String(), output.stderr.String()
	if output.overflow {
		err = fmt.Errorf("executable tool output exceeds %d bytes", executableOutputLimit)
	} else if ctx.Err() != nil {
		err = fmt.Errorf("executable tool interrupted: %w", ctx.Err())
	} else if err != nil {
		err = fmt.Errorf("executable tool failed: %w", err)
	}
	if err != nil {
		if display.Stdout != "" {
			err = fmt.Errorf("%w\nstdout:\n%s", err, display.Stdout)
		}
		if display.Stderr != "" {
			err = fmt.Errorf("%w\nstderr:\n%s", err, display.Stderr)
		}
		return llm.ToolOut{Error: err, Display: display}
	}
	text := display.Stdout
	if display.Stderr != "" {
		if text != "" {
			text += "\n"
		}
		text += "stderr:\n" + display.Stderr
	}
	return llm.ToolOut{LLMContent: llm.TextContent(text), Display: display}
}
