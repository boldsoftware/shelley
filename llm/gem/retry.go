package gem

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/net/http/httpguts"
	"shelley.exe.dev/llm"
)

const maxAttempts = 16

// checkReachable rejects configuration every request fails on in transport,
// which Do would otherwise retry for minutes.
func checkReachable(endpoint, apiKey string) error {
	if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("gemini: invalid API URL %q: want http(s)://host[/path]", endpoint)
	}
	if !httpguts.ValidHeaderFieldValue(apiKey) {
		return errors.New("gemini: API key contains characters not allowed in an HTTP header")
	}
	return nil
}

// retryable reports whether a failed attempt may succeed if repeated: a 429
// or 5xx, or a failure to get any response at all, such as a refused or reset
// connection, but not a server certificate the client rejects. status is the
// attempt's HTTP status, or 0 if none arrived.
func retryable(ctx context.Context, err error, status int) bool {
	if ctx.Err() != nil {
		return false
	}
	if status != 0 {
		return status == http.StatusTooManyRequests || status >= 500
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return false
	}
	// http.Client.Do reports transport failures as *url.Error.
	_, ok := errors.AsType[*url.Error](err)
	return ok
}

func backoffOrDefault(backoff []time.Duration) []time.Duration {
	if len(backoff) == 0 {
		return llm.DefaultBackoff
	}
	return backoff
}

// retriesExhaustedError ends a request whose retries ran out on a failure
// that may yet clear: the UI offers Retry, and the agent loop does not start
// the backoff over.
type retriesExhaustedError struct{ err error }

func (e *retriesExhaustedError) Error() string { return e.err.Error() }
func (e *retriesExhaustedError) Unwrap() error { return e.err }

func (e *retriesExhaustedError) RequestErrorInfo() llm.RequestErrorInfo {
	return llm.RequestErrorInfo{Retryable: true, NoImmediateRetry: true}
}
