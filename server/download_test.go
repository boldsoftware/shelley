package server

import (
	"bytes"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"shelley.exe.dev/execfile"
)

func TestHandleDownload(t *testing.T) {
	t.Parallel()
	h := NewTestHarness(t)
	dir := t.TempDir()
	// A binary with no extension, as a build leaves one, bigger than the
	// editor takes.
	bin := filepath.Join(dir, "exedevd-darwin-arm64")
	body := bytes.Repeat([]byte{0xcf, 0xfa, 0xed, 0xfe, 0, 1, 2, 0xff}, (maxEditableFileBytes/8)+1)
	if err := execfile.WriteFile(bin, body, 0o755); err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.server.handleDownload(w, httptest.NewRequest(http.MethodGet, "/api/download?path="+url.QueryEscape(path), nil))
		return w
	}

	t.Run("sends_the_bytes_to_save", func(t *testing.T) {
		w := get(bin)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", w.Code, w.Body)
		}
		if !bytes.Equal(w.Body.Bytes(), body) {
			t.Errorf("sent %d bytes, want the file's %d", w.Body.Len(), len(body))
		}
		cd := w.Header().Get("Content-Disposition")
		if disp, params, err := mime.ParseMediaType(cd); err != nil || disp != "attachment" || params["filename"] != "exedevd-darwin-arm64" {
			t.Errorf("Content-Disposition = %q, want an attachment named exedevd-darwin-arm64", cd)
		}
		for k, v := range map[string]string{
			"Content-Type":            "application/octet-stream",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "sandbox",
		} {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%s = %q, want %q", k, got, v)
			}
		}
	})

	t.Run("an_html_file_is_saved_not_shown", func(t *testing.T) {
		page := filepath.Join(dir, "page.html")
		if err := os.WriteFile(page, []byte("<script>alert(1)</script>"), 0o644); err != nil {
			t.Fatal(err)
		}
		w := get(page)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/octet-stream" {
			t.Errorf("got %d %q, want 200 octet-stream", w.Code, w.Header().Get("Content-Type"))
		}
	})

	for name, tt := range map[string]struct {
		path string
		code int
	}{
		"relative":  {"exedevd-darwin-arm64", http.StatusBadRequest},
		"missing":   {filepath.Join(dir, "nope"), http.StatusNotFound},
		"directory": {dir, http.StatusNotFound},
		"no_path":   {"", http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			if w := get(tt.path); w.Code != tt.code {
				t.Errorf("expected %d, got %d: %s", tt.code, w.Code, w.Body)
			}
		})
	}
}
