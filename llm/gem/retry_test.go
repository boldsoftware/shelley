package gem

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"shelley.exe.dev/llm"
)

// geminiAPI is a fake Gemini API that refuses its first connections, as
// when the LLM gateway is briefly down.
type geminiAPI struct {
	url   string
	httpc *http.Client
	dials atomic.Int32
}

func newGeminiAPI(t *testing.T, refusals int32) *geminiAPI {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.HasSuffix(r.URL.Path, "/interactions") {
			io.WriteString(w, "data: "+`{"event_type":"interaction.completed","interaction":{"status":"completed","usage":{"total_input_tokens":1},"outputs":[{"type":"model_output","content":[{"type":"text","text":"pong"}]}]}}`+"\n\n")
			return
		}
		io.WriteString(w, geminiSSE(`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"pong"}]}}],"usageMetadata":{"promptTokenCount":1}}`))
	}))
	t.Cleanup(srv.Close)
	// A port nothing listens on refuses connections.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refused := closed.Addr().String()
	closed.Close()
	api := &geminiAPI{url: srv.URL + "/v1beta"}
	api.httpc = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			addr := srv.Listener.Addr().String()
			if api.dials.Add(1) <= refusals {
				addr = refused
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	return api
}

// geminiServices returns each Gemini transport's service, talking to api.
func geminiServices(api *geminiAPI) map[string]llm.Service {
	noWait := []time.Duration{0}
	return map[string]llm.Service{
		"generateContent": &Service{Model: "test", APIKey: "key", URL: api.url, HTTPC: api.httpc, Backoff: noWait},
		"interactions":    &InteractionsService{Model: "test", APIKey: "key", URL: api.url, HTTPC: api.httpc, Backoff: noWait},
	}
}

// A refused connection is the gateway blinking, not a verdict on the request:
// retry it with backoff, as the Anthropic and OpenAI clients do.
func TestGeminiRetriesRefusedConnections(t *testing.T) {
	for name := range geminiServices(&geminiAPI{}) {
		t.Run(name, func(t *testing.T) {
			api := newGeminiAPI(t, 2)
			var retries []llm.RetryEvent
			res, err := geminiServices(api)[name].Do(t.Context(), &llm.Request{
				Messages: []llm.Message{llm.UserStringMessage("ping")},
				OnRetry:  func(ev llm.RetryEvent) { retries = append(retries, ev) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := res.Content[0].Text; got != "pong" {
				t.Fatalf("response %q, want pong", got)
			}
			if api.dials.Load() != 3 || len(retries) != 2 || !strings.Contains(retries[0].Err, "connection refused") || retries[0].Provider != "gemini" {
				t.Fatalf("dials=%d retries=%+v, want 3 dials and 2 retries on the refusals", api.dials.Load(), retries)
			}
		})
	}
}

// When the gateway stays down, the turn ends with a Retry button, and the
// agent loop does not start the backoff over.
func TestGeminiRefusedConnectionsRunOut(t *testing.T) {
	for name := range geminiServices(&geminiAPI{}) {
		t.Run(name, func(t *testing.T) {
			api := newGeminiAPI(t, 1000)
			_, err := geminiServices(api)[name].Do(t.Context(), &llm.Request{Messages: []llm.Message{llm.UserStringMessage("ping")}})
			if !errors.Is(err, syscall.ECONNREFUSED) {
				t.Fatalf("error %v, want the refusal", err)
			}
			if info, ok := llm.RequestErrorInfoFromError(err); !ok || !info.Retryable || !info.NoImmediateRetry {
				t.Fatalf("request error info %+v (%v), want retryable without immediate retry", info, ok)
			}
			if api.dials.Load() != 16 {
				t.Fatalf("dials=%d, want 16", api.dials.Load())
			}
		})
	}
}

// Canceling stops the retries at once.
func TestGeminiRefusedConnectionCanceled(t *testing.T) {
	for name := range geminiServices(&geminiAPI{}) {
		t.Run(name, func(t *testing.T) {
			api := newGeminiAPI(t, 1000)
			ctx, cancel := context.WithCancel(t.Context())
			_, err := geminiServices(api)[name].Do(ctx, &llm.Request{
				Messages: []llm.Message{llm.UserStringMessage("ping")},
				OnRetry:  func(llm.RetryEvent) { cancel() },
			})
			if !errors.Is(err, context.Canceled) || api.dials.Load() != 1 {
				t.Fatalf("error %v after %d dials, want cancellation after 1", err, api.dials.Load())
			}
		})
	}
}

// A server certificate the client rejects is rejected every time: fail at
// once rather than retrying for minutes.
func TestGeminiRejectedCertificateFailsAtOnce(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	for name, svc := range geminiServices(&geminiAPI{url: srv.URL + "/v1beta", httpc: &http.Client{}}) {
		t.Run(name, func(t *testing.T) {
			retried := false
			_, err := svc.Do(t.Context(), &llm.Request{
				Messages: []llm.Message{llm.UserStringMessage("ping")},
				OnRetry:  func(llm.RetryEvent) { retried = true },
			})
			if _, ok := errors.AsType[*tls.CertificateVerificationError](err); !ok || retried {
				t.Fatalf("error %v (retried=%v), want the certificate rejection without retries", err, retried)
			}
		})
	}
}

// Configuration every request fails on in transport fails at once rather
// than retrying for minutes.
func TestGeminiRejectsUnreachableConfig(t *testing.T) {
	for name := range geminiServices(&geminiAPI{}) {
		for _, tc := range []struct{ url, key, want string }{
			{"localhost:8000/v1beta", "key", "invalid API URL"},
			{"/v1beta", "key", "invalid API URL"},
			{"", "key\n", "API key"},
		} {
			t.Run(name+" "+tc.want, func(t *testing.T) {
				api := newGeminiAPI(t, 0)
				if tc.url != "" {
					api.url = tc.url
				}
				svc := geminiServices(api)[name]
				switch s := svc.(type) {
				case *Service:
					s.APIKey = tc.key
				case *InteractionsService:
					s.APIKey = tc.key
				}
				retried := false
				_, err := svc.Do(t.Context(), &llm.Request{
					Messages: []llm.Message{llm.UserStringMessage("ping")},
					OnRetry:  func(llm.RetryEvent) { retried = true },
				})
				if err == nil || !strings.Contains(err.Error(), tc.want) || retried || api.dials.Load() != 0 {
					t.Fatalf("error %v (retried %v, %d dials), want %q at once", err, retried, api.dials.Load(), tc.want)
				}
			})
		}
	}
}
