package lazycue

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const headingSteps = `[{"action":"navigate","url":"/"},{"action":"assert_visible","selector":"h1","timeout":"0s"}]`

// flakyPage serves a page whose heading is missing from its first fails loads.
func flakyPage(t *testing.T, fails int32) string {
	var pages atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && pages.Add(1) > fails {
			_, _ = w.Write([]byte("<h1>Hello</h1>"))
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// captureLog collects what lazycue logs. Its callers aren't parallel, so
// the log is theirs alone.
func captureLog(t *testing.T) *syncBuffer {
	var b syncBuffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &b
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// A cached script that fails once and passes on a retry passes, but its
// result and summary say it was retried, and why, so flakes don't hide. Its
// log names the test, in a line CI's flake hunt reads as a failure of it.
func TestHarnessRecordsRetries(t *testing.T) {
	if os.Getenv("LAZYCUE_INTEGRATION") == "" {
		t.Skip("set LAZYCUE_INTEGRATION=1 to run LazyCue browser tests")
	}
	logs := captureLog(t)
	description := "The page has a heading."
	// Should every run fail, the heal fails fast rather than run an agent.
	h := New(Options{BaseURL: flakyPage(t, 1), CacheDir: t.TempDir(), AnthropicBaseURL: "http://127.0.0.1:1", Verbose: true})
	if err := SaveCachedTest(h.opts.CacheDir, description, []byte(headingSteps), 1, nil); err != nil {
		t.Fatal(err)
	}
	tb := &logTB{TB: t}
	h.Test(tb, Useful{}, description)
	if want := "\n        FAILED: TestHarnessRecordsRetries (1 of 2 cached runs) 🔁 flaky: passed on retry 1; first failure: step 1 (assert_visible)"; !strings.Contains(tb.indented(), want) {
		t.Errorf("log %q does not have %q", tb.logs, want)
	}
	if want := "[lazycue] TestHarnessRecordsRetries: cached test failed (step 1 (assert_visible)"; !strings.Contains(logs.String(), want) {
		t.Errorf("lazycue's log %q does not have %q", logs, want)
	}
	r := h.Results()
	if len(r) != 1 {
		t.Fatalf("%d results, want 1", len(r))
	}
	if !r[0].Pass || r[0].Mode != RunModeCached || r[0].Retries != 1 ||
		!strings.HasPrefix(r[0].RetryError, "step 1 (assert_visible)") {
		t.Fatalf("result %+v, want a cached pass after 1 retry, with the first run's failure", *r[0])
	}
	s := Summarize(r)
	if s.Retried != 1 || s.Tests[0].Name != "TestHarnessRecordsRetries" || s.Tests[0].Retries != 1 || s.Tests[0].RetryError != r[0].RetryError {
		t.Errorf("summary %+v, want 1 retried test, named, and its retry and failure", s)
	}
}

// A cached script that fails every run, then passes when healed, logs a
// line CI's flake hunt reads as a failure of the test, which says whether
// the heal changed the steps: if not, the test is flaky; if so, it may be,
// or the app changed.
func TestHarnessRecordsHeals(t *testing.T) {
	if os.Getenv("LAZYCUE_INTEGRATION") == "" {
		t.Skip("set LAZYCUE_INTEGRATION=1 to run LazyCue browser tests")
	}
	for _, tc := range []struct {
		name, steps, want string
		changed           bool
	}{
		{"same", headingSteps, "kept the steps: flaky", false},
		{"changed", `[{"action":"navigate","url":"/"},{"action":"wait_visible","selector":"h1"}]`, "changed the steps: flaky, or the app changed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			description := "The page has a heading."
			// The cached run and both retries fail; the agent's run passes.
			agent := fakeAgent(t, tc.steps)
			h := New(Options{BaseURL: flakyPage(t, 3), CacheDir: t.TempDir(), AnthropicBaseURL: agent})
			if err := SaveCachedTest(h.opts.CacheDir, description, []byte(headingSteps), 1, nil); err != nil {
				t.Fatal(err)
			}
			tb := &logTB{TB: t}
			h.Test(tb, Useful{}, description)
			r := h.Results()
			if len(r) != 1 || !r[0].Pass || r[0].Mode != RunModeHealed || r[0].Heal.StepsChanged != tc.changed {
				t.Fatalf("results %+v, want a healed pass", r)
			}
			want := fmt.Sprintf("\n        FAILED: %s (3 of 3 cached runs) 🩹 passed after a heal that %s; last failure: ", t.Name(), tc.want)
			if !strings.Contains(tb.indented(), want) {
				t.Errorf("log %q does not have %q", tb.logs, want)
			}
		})
	}
}

// fakeAgent is an Anthropic API whose model submits steps as its final test.
func fakeAgent(t *testing.T, steps string) string {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input, _ := json.Marshal(map[string]any{"steps": json.RawMessage(steps), "final": true})
		_ = json.NewEncoder(w).Encode(apiResponse{
			StopReason: "tool_use",
			Content:    []apiContentBlock{{Type: "tool_use", ID: "1", Name: "run_steps", Input: input}},
		})
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

// logTB records what a test logs.
type logTB struct {
	testing.TB
	logs string
}

func (l *logTB) Logf(format string, args ...any) {
	l.TB.Helper()
	l.logs += fmt.Sprintf(format, args...)
	l.TB.Logf(format, args...)
}

// indented is the log as go test prints it: lines after a call's first are
// indented 8 spaces.
func (l *logTB) indented() string {
	return strings.ReplaceAll(l.logs, "\n", "\n        ")
}
