package client

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// `shelley partyline` sends this conversation's requests to Shelley and
// prints its answers: a failure's to stderr, exiting 1.
func TestPartylineCommand(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req map[string]string
		json.Unmarshal(body, &req)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r.Method+" "+r.URL.Path+" "+req["line"]+"|"+req["name"]+"|"+req["text"]+"|"+req["slug"]+"|"+req["topic"])
		if req["text"] == "stale\n" {
			w.WriteHeader(http.StatusConflict)
		}
		io.WriteString(w, "answer\n")
	}))
	defer srv.Close()
	t.Setenv("SHELLEY_CONVERSATION_ID", "c1")
	run := func(stdin string, args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runPartyline(append([]string{"-url", srv.URL}, args...), strings.NewReader(stdin), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}

	for _, args := range [][]string{{"join", "L", "-as", "me"}, {"post", "L"}, {"leave", "L"}, {"close", "L"}, {}, {"new", "-slug", "s", "the topic"}, {"new"}} {
		if code, out, errOut := run("hello\n", args...); code != 0 || out != "answer\n" || errOut != "" {
			t.Fatalf("%q: exit %d, %q, %q", args, code, out, errOut)
		}
	}
	if code, out, errOut := run("stale\n", "post", "L"); code != 1 || out != "" || errOut != "answer\n" {
		t.Fatalf("conflict: exit %d, %q, %q", code, out, errOut)
	}
	if code, _, _ := run("", "-conversation", "c2", "leave", "L"); code != 0 {
		t.Fatalf("-conversation: exit %d", code)
	}
	want := []string{
		"POST /api/conversation/c1/partylines/join L|me|||",
		"POST /api/conversation/c1/partylines/post L||hello\n||",
		"POST /api/conversation/c1/partylines/leave L||||",
		"POST /api/conversation/c1/partylines/close L||||",
		"GET /api/conversation/c1/partylines ||||",
		"POST /api/conversation/c1/partylines/new |||s|the topic",
		"POST /api/conversation/c1/partylines/new ||||hello\n",
		"POST /api/conversation/c1/partylines/post L||stale\n||",
		"POST /api/conversation/c2/partylines/leave L||||",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	for _, args := range [][]string{{"join"}, {"shout", "L"}, {"join", "L", "M"}, {"new", "a", "b"}} {
		if code, _, _ := run("", args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
	t.Setenv("SHELLEY_CONVERSATION_ID", "")
	if code, _, errOut := run("", "leave", "L"); code != 2 || !strings.Contains(errOut, "no conversation") {
		t.Errorf("no conversation: exit %d, %q", code, errOut)
	}
}
