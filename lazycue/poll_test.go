package lazycue

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestParseTimeout(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]time.Duration{"": time.Minute, "soon": time.Minute, "-1s": time.Minute, "0s": 0, "2s": 2 * time.Second} {
		if got := parseTimeout(s, time.Minute); got != want {
			t.Errorf("parseTimeout(%q) = %s, want %s", s, got, want)
		}
	}
}

// A step with timeout 0 checks once, without polling, and gives its check
// the default timeout to answer: its condition is either met when it runs
// or not, which a loaded host takes no time off.
func TestTimeoutZeroChecksOnce(t *testing.T) {
	t.Parallel()
	br := &Browser{}
	notMet := errors.New("not met")
	for _, want := range []error{nil, notMet} {
		checks := 0
		err := br.pollCheck(context.Background(), context.Background(), 0, func(ctx context.Context) error {
			checks++
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) < defaultStepTimeout/2 {
				t.Errorf("check's deadline %v (%t), want about %s away", deadline, ok, defaultStepTimeout)
			}
			return want
		})
		if err != want || checks != 1 {
			t.Errorf("pollCheck = %v after %d checks, want %v after 1", err, checks, want)
		}
	}
	for _, got := range []string{"x", "y"} {
		probes := 0
		out, err := expectResult(context.Background(), Step{Action: ActionEval, Expect: ptr("x")}, 0, func() (string, error) {
			probes++
			return got, nil
		})
		wantErr := ""
		if got != "x" {
			wantErr = `eval: expected "x", got "y"`
		}
		if errStr := errString(err); out != got || errStr != wantErr || probes != 1 {
			t.Errorf("expectResult = %q, %q after %d probes, want %q, %q after 1", out, errStr, probes, got, wantErr)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The deadline cuts short a probe that would have answered, and its error
// says nothing of the result, so the result of the probe before it stands,
// even an empty one.
func TestExpectResultKeepsAResultOverAProbeCutShort(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		probes := 0
		_, err := expectResult(context.Background(), Step{Action: ActionEval, Expect: ptr("x")}, 100*time.Millisecond, func() (string, error) {
			probes++
			if probes == 1 {
				return "", nil
			}
			return "", context.DeadlineExceeded
		})
		if want := `timeout after 100ms: eval: expected "x", got ""`; errString(err) != want || probes != 2 {
			t.Errorf("expectResult = %v after %d probes, want %s after 2", err, probes, want)
		}
	})
}
