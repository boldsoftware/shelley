// Package execfile writes files that are about to be executed.
//
// Linux will not execute a file that any process has open for writing; execve
// fails with ETXTBSY ("text file busy"), or a script's shebang with "bad
// interpreter: Text file busy". Go opens files close-on-exec, but a process
// that another goroutine forks while the file is open inherits the descriptor
// and holds it until it execs, which on a loaded machine can take long enough
// for the file to be written, closed, and run in the meantime
// (https://go.dev/issue/22315). Renaming or linking the file does not help: it
// is the same inode.
package execfile

import (
	"os"
	"syscall"
)

// WriteFile is os.WriteFile for a file that this process, or a process it
// starts, will execute. It holds syscall.ForkLock for reading while name is
// open, as the syscall package asks of code that creates descriptors which
// must not leak into a fork: os/exec takes it for writing to fork, so no
// process can be forked until name is closed.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(name, data, perm)
}
