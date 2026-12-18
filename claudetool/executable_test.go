package claudetool

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"shelley.exe.dev/execfile"
)

func executableFixture(t *testing.T, script string) ExecutableTool {
	t.Helper()
	path := filepath.Join(t.TempDir(), "read_logs")
	if err := execfile.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return ExecutableTool{Name: "read_logs", Path: path, Help: "Read logs"}
}

func TestSuggestExecutableName(t *testing.T) {
	long := strings.Repeat("a", 64)
	registered := []ExecutableTool{{Name: "deploy"}, {Name: "deploy_2"}, {Name: "dev_deploy"}, {Name: long}}
	for path, want := range map[string]string{
		"/usr/bin/My-special__Tool.SH": "my_special_tool",
		"/bin/--a.b..c.py":             "a_b_c",
		"/bin/☃.js":                    "tool",
		"/opt/prod/bin/deploy.sh":      "prod_deploy",
		"/opt/dev/scripts/deploy":      "deploy_3",
		"/usr/local/bin/deploy":        "deploy_3",
		"/usr/bin/bash":                "bash_2",
		"/bin/" + long + "extra":       long[:62] + "_2",
	} {
		if got := SuggestExecutableName(path, registered); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}

func TestHelpExecutable(t *testing.T) {
	d := executableFixture(t, `test "$#" = 1 && test "$1" = --help && test -z "$(cat)" || exit 1
printf 'usage text'`)
	got, err := HelpExecutable(t.Context(), d.Path, d.Name, "hint")
	if err != nil || got.Name != "read_logs" || got.Path != d.Path || got.Hint != "hint" || got.Help != "usage text" {
		t.Fatalf("help: %+v, %v", got, err)
	}
	d = executableFixture(t, `printf 'usage on stderr\n' >&2`)
	if got, err := HelpExecutable(t.Context(), d.Path, d.Name, ""); err != nil || got.Help != "usage on stderr" {
		t.Fatalf("help on stderr: %+v, %v", got, err)
	}
	d = executableFixture(t, `printf 'invalid option\nUsage: read_logs FILE\n' >&2; exit 1`)
	if got, err := HelpExecutable(t.Context(), d.Path, d.Name, ""); err != nil || !strings.Contains(got.Help, "Usage: read_logs FILE") {
		t.Fatalf("usage with nonzero exit: %+v, %v", got, err)
	}
	d = executableFixture(t, `if [ "$1" = -h ]; then printf 'short help'; else printf 'unknown option --help\n' >&2; exit 2; fi`)
	if got, err := HelpExecutable(t.Context(), d.Path, d.Name, ""); err != nil || got.Help != "short help" {
		t.Fatalf("-h fallback: %+v, %v", got, err)
	}
	d = executableFixture(t, `if [ "$1" = -h ]; then printf 'Usage: read_logs -f\n' >&2; exit 1; fi`)
	if got, err := HelpExecutable(t.Context(), d.Path, d.Name, ""); err != nil || got.Help != "Usage: read_logs -f" {
		t.Fatalf("-h fallback on empty --help: %+v, %v", got, err)
	}
	for _, script := range []string{`exit 3`, `echo 'error: no usage: available'; exit 1`, `echo 'Usage: read_logs FILE'; kill -TERM $$`, `yes x`, `exit 0`} {
		d := executableFixture(t, script)
		if _, err := HelpExecutable(t.Context(), d.Path, d.Name, ""); err == nil {
			t.Fatal("expected error")
		}
	}
	d = executableFixture(t, `while :; do :; done`)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := HelpExecutable(ctx, d.Path, d.Name, ""); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("timeout: %v", err)
	}
	if _, err := HelpExecutable(t.Context(), "relative", d.Name, ""); err == nil {
		t.Fatal("expected relative path error")
	}
}

func TestExecutableValidation(t *testing.T) {
	base := executableFixture(t, "cat")
	for _, tc := range []struct {
		name   string
		change func(*ExecutableTool)
	}{
		{"invalid name", func(d *ExecutableTool) { d.Name = "bad name" }},
		{"reserved", func(d *ExecutableTool) { d.Name = "bash" }},
		{"alias", func(d *ExecutableTool) { d.Name = "apply_patch" }},
		{"parent", func(d *ExecutableTool) { d.Name = "message_parent" }},
		{"relative path", func(d *ExecutableTool) { d.Path = "tool" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			tc.change(&d)
			if err := ValidateExecutableTools([]ExecutableTool{d}); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	if err := ValidateExecutableTools([]ExecutableTool{base, base}); err == nil {
		t.Fatal("duplicate accepted")
	}
	if err := ValidateExecutableTools([]ExecutableTool{base}); err != nil {
		t.Fatal(err)
	}
}

func TestExecutableRun(t *testing.T) {
	t.Setenv("SHELLEY_TEST_PROVIDER_SECRET", "private")
	t.Setenv("ANTHROPIC_API_KEY", "sk-secret")
	t.Setenv("HOME", "/tmp/test-home")
	t.Setenv("LANG", "C.UTF-8")
	d := executableFixture(t, `test -z "${SHELLEY_TEST_PROVIDER_SECRET+x}" || exit 1
test -z "${ANTHROPIC_API_KEY+x}" || exit 1
test "$HOME" = "/tmp/test-home" || exit 1
test "$LANG" = "C.UTF-8" || exit 1
case ":$PATH:" in *:/usr/local/bin:*) ;; *) exit 1 ;; esac
printf '%s\n' "$#" "$1" "$2"; cat; printf 'warning' >&2`)
	tools, err := NewExecutableTools([]ExecutableTool{d}, func() string { return filepath.Dir(d.Path) })
	if err != nil {
		t.Fatal(err)
	}
	out := tools[0].Run(context.Background(), json.RawMessage(`{"args":["hello world","; echo bad"],"stdin":"input"}`))
	if out.Error != nil {
		t.Fatal(out.Error)
	}
	display := out.Display.(ExecutableToolDisplay)
	if display.Kind != "executable_tool" || display.Stdout != "2\nhello world\n; echo bad\ninput" || display.Stderr != "warning" {
		t.Fatalf("display: %+v", display)
	}
	wantText := display.Stdout + "\nstderr:\n" + display.Stderr
	if len(out.LLMContent) != 1 || out.LLMContent[0].Text != wantText {
		t.Fatalf("model content: %+v, want %q", out.LLMContent, wantText)
	}
	stderrOnly := executableFixture(t, `printf 'only stderr' >&2`)
	tools2, err := NewExecutableTools([]ExecutableTool{stderrOnly}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out2 := tools2[0].Run(context.Background(), json.RawMessage(`{"args":[]}`))
	if out2.Error != nil || len(out2.LLMContent) != 1 || out2.LLMContent[0].Text != "stderr:\nonly stderr" {
		t.Fatalf("stderr-only content: %+v", out2)
	}
	stdoutOnly := executableFixture(t, `printf 'only stdout'`)
	tools3, err := NewExecutableTools([]ExecutableTool{stdoutOnly}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out3 := tools3[0].Run(context.Background(), json.RawMessage(`{"args":[]}`))
	if out3.Error != nil || len(out3.LLMContent) != 1 || out3.LLMContent[0].Text != "only stdout" {
		t.Fatalf("stdout-only content: %+v", out3)
	}
	for _, input := range []string{`{}`, `{"args":null}`, `{"args":[null]}`, `{"args":[3]}`, `{"args":[],"stdin":null}`, `{"args":[],"stdin":3}`, `{"args":[],"extra":1}`, `{"args":[],"args":[]}`, `{"args":[]} {}`, `oops`} {
		out = tools[0].Run(context.Background(), json.RawMessage(input))
		if out.Error == nil || out.Display.(ExecutableToolDisplay).Kind != "executable_tool" {
			t.Fatalf("input %s: %+v", input, out)
		}
	}
}

func TestExecutableErrors(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"exit", `echo fail >&2; exit 7`, "exit status 7"},
		{"output limit", `head -c 70000 /dev/zero`, "exceeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := executableFixture(t, tc.script)
			tools, err := NewExecutableTools([]ExecutableTool{d}, nil)
			if err != nil {
				t.Fatal(err)
			}
			out := tools[0].Run(context.Background(), json.RawMessage(`{"args":[]}`))
			if out.Error == nil || !strings.Contains(out.Error.Error(), tc.want) {
				t.Fatalf("error: %v", out.Error)
			}
			display := out.Display.(ExecutableToolDisplay)
			if len(display.Stdout)+len(display.Stderr) > executableOutputLimit {
				t.Fatal("output not bounded")
			}
		})
	}
	d := executableFixture(t, `cat`)
	d.Path = filepath.Join(t.TempDir(), "read_logs")
	tools, err := NewExecutableTools([]ExecutableTool{d}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := tools[0].Run(context.Background(), json.RawMessage(`{"args":[]}`)); out.Error == nil {
		t.Fatal("expected start error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := tools[0].Run(ctx, json.RawMessage(`{"args":[]}`)); out.Error == nil || !strings.Contains(out.Error.Error(), "interrupted") {
		t.Fatalf("cancellation: %v", out.Error)
	}
}

func TestExecutableCancelsProcessGroup(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("checks Linux process state")
	}
	pidPath := filepath.Join(t.TempDir(), "pid")
	d := executableFixture(t, `sh -c 'echo $$ > "$1"; while :; do :; done' sh '`+pidPath+`' & wait`)
	tools, err := NewExecutableTools([]ExecutableTool{d}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	out := tools[0].Run(ctx, json.RawMessage(`{"args":[]}`))
	if out.Error == nil || !strings.Contains(out.Error.Error(), "deadline exceeded") {
		t.Fatalf("cancellation: %v", out.Error)
	}
	pidBytes, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidBytes)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
		if os.IsNotExist(err) || errors.Is(err, syscall.ESRCH) || err == nil && strings.Contains(string(stat), ") Z ") {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("child %d survived group cancellation: %s, %v", pid, stat, err)
		}
		runtime.Gosched()
	}
}

func TestToolSetExecutableTools(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte(testSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	d := executableFixture(t, "cat key; exit 1")
	ts := NewToolSet(t.Context(), ToolSetConfig{DisableAllTools: true})
	defer ts.Cleanup()
	ts.WorkingDir().Set(dir)
	if err := ts.AddExecutableTools([]ExecutableTool{d}, testSecrets{}); err != nil {
		t.Fatal(err)
	}
	if len(ts.Tools()) != 1 || ts.Tools()[0].Name != d.Name {
		t.Fatalf("tools: %+v", ts.Tools())
	}
	out := ts.Tools()[0].Run(t.Context(), json.RawMessage(`{"args":[]}`))
	if out.Error == nil || strings.Contains(out.Error.Error(), testSecret) || !strings.Contains(out.Error.Error(), testMarker) {
		t.Fatalf("redacted error: %v", out.Error)
	}
	display, err := json.Marshal(out.Display)
	if err != nil || strings.Contains(string(display), testSecret) || !strings.Contains(string(display), testMarker) {
		t.Fatalf("redacted display: %s, %v", display, err)
	}
	if err := ts.AddExecutableTools([]ExecutableTool{d}, nil); err == nil || len(ts.Tools()) != 1 {
		t.Fatalf("duplicate addition: %v", err)
	}
	success := executableFixture(t, "cat key")
	success.Path = filepath.Join(filepath.Dir(success.Path), "read_other")
	if err := os.Rename(filepath.Join(filepath.Dir(success.Path), "read_logs"), success.Path); err != nil {
		t.Fatal(err)
	}
	success.Name = "read_other"
	if err := ts.AddExecutableTools([]ExecutableTool{success}, testSecrets{}); err != nil {
		t.Fatal(err)
	}
	out = ts.Tools()[1].Run(t.Context(), json.RawMessage(`{"args":[]}`))
	if out.Error != nil || len(out.LLMContent) != 1 || out.LLMContent[0].Text != testMarker {
		t.Fatalf("redacted result: %+v", out)
	}
	display, err = json.Marshal(out.Display)
	if err != nil || strings.Contains(string(display), testSecret) || !strings.Contains(string(display), testMarker) {
		t.Fatalf("redacted success display: %s, %v", display, err)
	}
}
