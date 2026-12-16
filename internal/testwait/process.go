//go:build unix

package testwait

import (
	"errors"
	"syscall"
	"testing"
)

// Alive reports whether a process with pid exists.
func Alive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// Gone waits until no process has pid.
func Gone(tb testing.TB, pid int) {
	tb.Helper()

	Untilf(tb, func() bool { return !Alive(pid) }, "pid %d exits", pid)
}
