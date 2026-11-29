package server

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// With -listen-unix, the web UI is reachable only through a Unix socket (say,
// behind a launcher's authenticating proxy). That listener must still get the
// browser-facing middleware.
func TestStartWithUnixWebListener(t *testing.T) {
	t.Parallel()
	s, _, _ := newTestServer(t)

	// t.TempDir() can exceed the 104-byte sun_path limit on macOS.
	dir, err := os.MkdirTemp("", "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "web.sock")
	listener, err := ListenWebUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	started := make(chan error, 1)
	go func() { started <- s.StartWithListeners(listener, "") }()

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}
	type result struct {
		resp *http.Response
		err  error
	}
	do := func(req *http.Request) *http.Response {
		t.Helper()
		done := make(chan result, 1)
		go func() {
			resp, err := client.Do(req)
			done <- result{resp, err}
		}()
		select {
		case err := <-started:
			t.Fatalf("server exited: %v", err)
		case r := <-done:
			if r.err != nil {
				t.Fatal(r.err)
			}
			r.resp.Body.Close()
			return r.resp
		}
		return nil
	}

	get, _ := http.NewRequest("GET", "http://shelley/version", nil)
	if resp := do(get); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /version = %d, want 200", resp.StatusCode)
	}

	post, _ := http.NewRequest("POST", "http://shelley/api/conversations/new", strings.NewReader("{}"))
	post.Header.Set("Sec-Fetch-Site", "cross-site")
	if resp := do(post); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d, want 403 (CSRF protection)", resp.StatusCode)
	}
	if s.listenPort != 0 {
		t.Fatalf("listenPort = %d, want 0 for a Unix listener", s.listenPort)
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestListenWebUnix(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	path := filepath.Join(dir, "web.sock")

	ln, err := ListenWebUnix(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	// A live socket is not ours to take.
	if _, err := ListenWebUnix(path); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("second listen err = %v, want in use", err)
	}
	ln.Close()

	// A stale socket file (nobody listening) is replaced.
	// Bind without listen(2) so a parallel test's fork/exec cannot inherit a
	// listening fd across close and make DialTimeout falsely see it as live.
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		syscall.Close(fd)
		t.Fatal(err)
	}
	syscall.Close(fd)
	ln, err = ListenWebUnix(path)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	ln.Close()

	// A regular file is never removed.
	file := filepath.Join(dir, "file")
	os.WriteFile(file, []byte("x"), 0o600)
	if _, err := ListenWebUnix(file); err == nil {
		t.Fatal("listened over a regular file")
	}
	if b, _ := os.ReadFile(file); string(b) != "x" {
		t.Fatal("regular file clobbered")
	}
}

// sun_path is 104 bytes on macOS and 108 on Linux, NUL included. Say so
// instead of failing with bind's EINVAL.
func TestListenWebUnixPathTooLong(t *testing.T) {
	t.Parallel()
	dir := shortTempDir(t)
	path := filepath.Join(dir, strings.Repeat("x", maxUnixSocketPath)+".sock")
	_, err := ListenWebUnix(path)
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("err = %v, want too long", err)
	}
	fits := filepath.Join(dir, strings.Repeat("y", maxUnixSocketPath-len(dir)-1))
	if len(fits) != maxUnixSocketPath {
		t.Fatalf("test setup: len %d", len(fits))
	}
	ln, err := ListenWebUnix(fits)
	if err != nil {
		t.Fatalf("path of exactly %d bytes: %v", maxUnixSocketPath, err)
	}
	ln.Close()
}
