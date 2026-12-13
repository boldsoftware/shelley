//go:build unix

package execfile

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// WriteFile keeps forks out while the file is open. Writing more than a pipe
// holds to a FIFO keeps WriteFile from closing it until this test has read
// it all, and meanwhile shows whether ForkLock is held.
func TestWriteFileExcludesForks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte("#!/bin/sh\n" + strings.Repeat("#\n", 1<<20))
	done := make(chan error, 1)
	go func() { done <- WriteFile(path, data, 0o755) }()

	// Opening the read side waits for WriteFile to open the write side.
	r, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if syscall.ForkLock.TryLock() {
		syscall.ForkLock.Unlock()
		t.Error("a fork could start while the file is open for writing")
	}
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, data) {
		t.Errorf("read %d bytes, want %d", len(b), len(data))
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !syscall.ForkLock.TryLock() {
		t.Fatal("ForkLock is still held after WriteFile returned")
	}
	syscall.ForkLock.Unlock()
}
