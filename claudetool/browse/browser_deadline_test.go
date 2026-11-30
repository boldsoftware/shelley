package browse

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"shelley.exe.dev/llm"
)

func TestBrowserActionContextUsesEarliestDeadline(t *testing.T) {
	timeout := 5 * time.Second
	toolDeadline := time.Now().Add(time.Second)
	toolCtx, stopTool := context.WithDeadline(t.Context(), toolDeadline)
	defer stopTool()
	browserCtx, stopBrowser := context.WithCancel(t.Context())
	defer stopBrowser()

	actionCtx, cancel := browserActionContext(toolCtx, browserCtx, timeout.String())
	defer cancel()

	deadline, ok := actionCtx.Deadline()
	if !ok {
		t.Fatal("action context has no deadline")
	}
	if deadline.After(toolDeadline) {
		t.Fatalf("action deadline %v is later than tool deadline %v", deadline, toolDeadline)
	}
}

func TestBrowserActionContextTimeoutIsDeadlineExceeded(t *testing.T) {
	actionCtx, cancel := browserActionContext(t.Context(), t.Context(), time.Millisecond.String())
	defer cancel()

	<-actionCtx.Done()
	if actionCtx.Err() != context.DeadlineExceeded {
		t.Fatalf("action context error = %v, want %v", actionCtx.Err(), context.DeadlineExceeded)
	}
}

func TestBrowserActionContextHonorsToolCancellation(t *testing.T) {
	toolCtx, stopTool := context.WithCancel(t.Context())
	actionCtx, cancel := browserActionContext(toolCtx, t.Context(), time.Hour.String())
	defer cancel()

	stopTool()
	<-actionCtx.Done()
	if actionCtx.Err() != context.Canceled {
		t.Fatalf("action context error = %v, want %v", actionCtx.Err(), context.Canceled)
	}
}

func TestBrowserActionContextHonorsBrowserCancellation(t *testing.T) {
	browserCtx, stopBrowser := context.WithCancel(t.Context())
	actionCtx, cancel := browserActionContext(t.Context(), browserCtx, time.Hour.String())
	defer cancel()

	stopBrowser()
	<-actionCtx.Done()
	if actionCtx.Err() != context.Canceled {
		t.Fatalf("action context error = %v, want %v", actionCtx.Err(), context.Canceled)
	}
}

func TestNavigateExpressionNeverResolvingPromiseStopsOnTimeoutOrCallerCancel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping browser integration in short mode")
	}
	for _, tc := range []struct {
		name       string
		timeout    string
		cancelCall bool
		wantErr    error
	}{
		{name: "action timeout", timeout: "1s", wantErr: context.DeadlineExceeded},
		{name: "caller cancellation", timeout: "10s", cancelCall: true, wantErr: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pageReady := make(chan struct{}, 1)
			evalStarted := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/":
					w.Header().Set("Content-Type", "text/html")
					_, _ = w.Write([]byte(`<script>fetch("/ready")</script>`))
				case "/ready":
					pageReady <- struct{}{}
				case "/started":
					evalStarted <- struct{}{}
				}
			}))
			defer server.Close()

			toolCtx, cancelTool := context.WithCancel(t.Context())
			defer cancelTool()
			tools := NewBrowseTools(toolCtx, 0)
			t.Cleanup(tools.Close)
			if _, err := tools.GetBrowserContext(); err != nil {
				if browserUnavailable(err.Error()) {
					t.Skipf("browser unavailable: %v", err)
				}
				t.Fatalf("start browser: %v", err)
			}
			tool := tools.CombinedTool()
			callCtx, cancelCall := context.WithCancel(toolCtx)
			defer cancelCall()
			result := make(chan llm.ToolOut, 1)
			go func() {
				input := `{"action":"navigate","url":"` + server.URL + `","expression":"fetch('/started'); new Promise(() => {})","timeout":"` + tc.timeout + `"}`
				result <- tool.Run(callCtx, []byte(input))
			}()
			select {
			case <-pageReady:
			case <-time.After(5 * time.Second):
				t.Fatal("page readiness signal not received")
			}
			select {
			case <-evalStarted:
			case <-time.After(5 * time.Second):
				t.Fatal("evaluation start signal not received")
			}
			if tc.cancelCall {
				cancelCall()
			}

			select {
			case out := <-result:
				if out.Error == nil {
					t.Fatalf("evaluation unexpectedly succeeded: %+v", out)
				}
				if !errors.Is(out.Error, tc.wantErr) && !strings.Contains(out.Error.Error(), tc.wantErr.Error()) {
					t.Fatalf("evaluation error = %v, want %v", out.Error, tc.wantErr)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("never-resolving evaluation did not stop")
			}
		})
	}
}
