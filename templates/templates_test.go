package templates

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestListAndUnpack(t *testing.T) {
	names, err := List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	foundGo := false
	for _, n := range names {
		if n == "go" {
			foundGo = true
		}
	}
	if !foundGo {
		t.Fatalf("List() = %v, want to contain %q", names, "go")
	}

	dest := t.TempDir()
	if err := Unpack("go", dest); err != nil {
		t.Fatalf("Unpack(go): %v", err)
	}
	for _, rel := range []string{"go.mod", "cmd/srv/main.go", "srv/server.go"} {
		if _, err := os.Stat(filepath.Join(dest, rel)); err != nil {
			t.Errorf("expected unpacked file %s: %v", rel, err)
		}
	}
}

func TestPackTemplatesDeterministic(t *testing.T) {
	script := filepath.Join("..", "scripts", "pack-templates.py")

	makeTree := func(root string, mtime time.Time) string {
		tpl := filepath.Join(root, "sample")
		if err := os.MkdirAll(filepath.Join(tpl, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		files := map[string]struct {
			body string
			mode os.FileMode
		}{
			"README.md":     {"hello\n", 0o644},
			"sub/run.sh":    {"#!/bin/sh\necho hi\n", 0o755},
			".DS_Store":     {"junk", 0o644},
			"sub/.DS_Store": {"junk", 0o644},
			"sub/data.txt":  {"data\n", 0o644},
		}
		for rel, f := range files {
			p := filepath.Join(tpl, rel)
			if err := os.WriteFile(p, []byte(f.body), f.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(p, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("README.md", filepath.Join(tpl, "link.md")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(tpl, "sub"), mtime, mtime); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(tpl, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(root, "sample.tar.gz")
	}

	dirA := t.TempDir()
	dirB := t.TempDir()
	outA := makeTree(dirA, time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC))
	outB := makeTree(dirB, time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC))

	for _, dir := range []string{dirA, dirB} {
		cmd := exec.Command("python3", script, dir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pack-templates.py %s: %v\n%s", dir, err, out)
		}
	}

	bytesA, err := os.ReadFile(outA)
	if err != nil {
		t.Fatalf("read %s: %v", outA, err)
	}
	bytesB, err := os.ReadFile(outB)
	if err != nil {
		t.Fatalf("read %s: %v", outB, err)
	}
	if !bytes.Equal(bytesA, bytesB) {
		t.Fatalf("tarballs differ across mtimes/dirs (%d vs %d bytes)", len(bytesA), len(bytesB))
	}

	// mkstemp creates 0600 files; pack-templates.py should restore 0644.
	if st, err := os.Stat(outA); err != nil {
		t.Fatal(err)
	} else if got := st.Mode().Perm(); got != 0o644 {
		t.Errorf("tarball mode = %04o, want 0644", got)
	}

	// Verify archive contents, normalized headers, and .DS_Store exclusion.
	gz, err := gzip.NewReader(bytes.NewReader(bytesA))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	got := map[string]tar.Header{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar.Next: %v", err)
		}
		if hdr.Uid != 0 || hdr.Gid != 0 || hdr.Uname != "" || hdr.Gname != "" {
			t.Errorf("entry %s has non-zero owner: uid=%d gid=%d uname=%q gname=%q",
				hdr.Name, hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname)
		}
		if !hdr.ModTime.Equal(time.Unix(0, 0)) {
			t.Errorf("entry %s has mtime=%v, want epoch 0", hdr.Name, hdr.ModTime)
		}
		got[filepath.Clean(hdr.Name)] = *hdr
	}

	for _, excluded := range []string{".DS_Store", "sub/.DS_Store"} {
		if _, ok := got[excluded]; ok {
			t.Errorf("archive unexpectedly contains %s", excluded)
		}
	}
	if h, ok := got["sub/run.sh"]; !ok || h.Mode&0o777 != 0o755 {
		t.Errorf("sub/run.sh header = %+v (ok=%v), want mode 0755", h, ok)
	}
	if h, ok := got["README.md"]; !ok || h.Mode&0o777 != 0o644 {
		t.Errorf("README.md header = %+v (ok=%v), want mode 0644", h, ok)
	}
	if h, ok := got["link.md"]; !ok || h.Typeflag != tar.TypeSymlink || h.Linkname != "README.md" {
		t.Errorf("link.md header = %+v (ok=%v), want symlink to README.md", h, ok)
	}

	// Re-running on unchanged inputs should not touch the output file's mtime.
	past := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(outA, past, past); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", script, dirA)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second pack-templates.py: %v\n%s", err, out)
	}
	st, err := os.Stat(outA)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(past) {
		t.Errorf("unchanged tarball was rewritten: mtime=%v, want %v", st.ModTime(), past)
	}
}
