//go:build unix

package procgroup

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	testTimeout = 10 * time.Second
	pollEvery   = 10 * time.Millisecond
	stopGrace   = 200 * time.Millisecond
	stopMargin  = 5 * time.Second
	longSleep   = "300"
)

func start(t *testing.T, spec Spec) *Group {
	t.Helper()

	group, err := Start(spec)
	if err != nil {
		t.Fatalf("start %q: %v", spec.Argv, err)
	}

	t.Cleanup(func() {
		stopErr := group.Stop(t.Context(), 0)
		if stopErr != nil {
			t.Errorf("cleanup stop %q: %v", spec.Argv, stopErr)
		}
	})

	return group
}

func startReporting(t *testing.T, script string) (*Group, int) {
	t.Helper()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() { _ = reader.Close() })

	group := start(t, Spec{Argv: []string{"sh", "-c", script}, Stdout: writer})

	closeErr := writer.Close()
	if closeErr != nil {
		t.Fatalf("close pipe writer: %v", closeErr)
	}

	deadlineErr := reader.SetReadDeadline(time.Now().Add(testTimeout))
	if deadlineErr != nil {
		t.Fatalf("set read deadline: %v", deadlineErr)
	}

	line, err := bufio.NewReader(reader).ReadString('\n')
	if err != nil {
		t.Fatalf("read reported line of %q: %v", script, err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("parse pid from %q: %v", line, err)
	}

	return group, pid
}

func alive(pid int) bool {
	return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

func requireGone(t *testing.T, pid int) {
	t.Helper()

	deadline := time.Now().Add(testTimeout)
	for alive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still exists after %v", pid, testTimeout)
		}

		time.Sleep(pollEvery)
	}
}

func requireClosed(t *testing.T, done <-chan struct{}) {
	t.Helper()

	select {
	case <-done:
	case <-time.After(testTimeout):
		t.Fatalf("not closed within %v", testTimeout)
	}
}

func stopWithin(ctx context.Context, t *testing.T, group *Group, grace time.Duration) time.Duration {
	t.Helper()

	began := time.Now()
	stopped := make(chan error, 1)

	go func() { stopped <- group.Stop(ctx, grace) }()

	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop %q: %v", group.argv, err)
		}
	case <-time.After(grace + stopMargin):
		t.Fatalf("stop %q did not return within %v", group.argv, grace+stopMargin)
	}

	return time.Since(began)
}

func TestStartRejectsEmptyArgv(t *testing.T) {
	t.Parallel()

	_, err := Start(Spec{})
	if !errors.Is(err, ErrEmptyArgv) {
		t.Fatalf("got %v, want %v", err, ErrEmptyArgv)
	}
}

func TestStartReportsUnknownProgram(t *testing.T) {
	t.Parallel()

	argv := []string{"procgroup-test-no-such-program"}

	_, err := Start(Spec{Argv: argv})
	if err == nil || !strings.Contains(err.Error(), argv[0]) {
		t.Fatalf("got %v, want an error naming %q", err, argv[0])
	}
}

func TestStartAppliesDirEnvAndOutput(t *testing.T) {
	t.Parallel()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}

	var stdout, stderr bytes.Buffer

	group := start(t, Spec{
		Argv:   []string{"sh", "-c", `pwd -P; printf '%s' "$PROCGROUP_TEST" >&2`},
		Dir:    dir,
		Env:    []string{"PROCGROUP_TEST=value"},
		Stdout: &stdout,
		Stderr: &stderr,
	})

	requireClosed(t, group.Done())

	if waitErr := group.Err(); waitErr != nil {
		t.Fatalf("wait error: %v", waitErr)
	}

	if got := strings.TrimSpace(stdout.String()); got != dir {
		t.Fatalf("stdout %q, want %q", got, dir)
	}

	if got := stderr.String(); got != "value" {
		t.Fatalf("stderr %q, want %q", got, "value")
	}
}

func TestStopRemovesBackgroundGrandchild(t *testing.T) {
	t.Parallel()

	group, child := startReporting(t, "sleep "+longSleep+" & echo $!; wait")

	stopWithin(t.Context(), t, group, stopGrace)

	requireGone(t, group.PID())
	requireGone(t, child)
}

func TestStopKillsChildIgnoringTerm(t *testing.T) {
	t.Parallel()

	group, _ := startReporting(t, "trap '' TERM; echo $$; exec sleep "+longSleep)

	if elapsed := stopWithin(t.Context(), t, group, stopGrace); elapsed < stopGrace {
		t.Fatalf("stop returned after %v, before the %v grace period", elapsed, stopGrace)
	}

	if got, want := group.ExitCode(), signalExitBase+int(syscall.SIGKILL); got != want {
		t.Fatalf("exit code %d, want %d", got, want)
	}
}

func TestStopContextEndsGraceEarly(t *testing.T) {
	t.Parallel()

	group, _ := startReporting(t, "trap '' TERM; echo $$; exec sleep "+longSleep)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if elapsed := stopWithin(ctx, t, group, testTimeout); elapsed >= testTimeout {
		t.Fatalf("stop with a cancelled context took %v, the whole %v grace period", elapsed, testTimeout)
	}
}

func TestStopRemovesChildOfExitedLeader(t *testing.T) {
	t.Parallel()

	group, child := startReporting(t, "sleep "+longSleep+" & echo $!")

	requireClosed(t, group.Done())

	if got := group.ExitCode(); got != 0 {
		t.Fatalf("exit code %d, want 0", got)
	}

	if !alive(child) {
		t.Fatalf("child %d gone before stop", child)
	}

	stopWithin(t.Context(), t, group, stopGrace)

	requireGone(t, child)
}

func TestStopTwiceAndRacingExit(t *testing.T) {
	t.Parallel()

	group := start(t, Spec{Argv: []string{"true"}})

	const callers = 4

	var wg sync.WaitGroup

	errs := make(chan error, callers)

	for range callers {
		wg.Go(func() { errs <- group.Stop(t.Context(), stopGrace) })
	}

	finished := make(chan struct{})

	go func() {
		wg.Wait()
		close(finished)
	}()

	requireClosed(t, finished)
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("stop: %v", err)
		}
	}

	stopWithin(t.Context(), t, group, stopGrace)
}

func TestExitCodeReportsLeaderStatus(t *testing.T) {
	t.Parallel()

	group := start(t, Spec{Argv: []string{"sh", "-c", "exit 3"}})

	requireClosed(t, group.Done())

	if got := group.ExitCode(); got != 3 {
		t.Fatalf("exit code %d, want 3", got)
	}
}

func TestExitCodeReportsSignal(t *testing.T) {
	t.Parallel()

	group := start(t, Spec{Argv: []string{"sleep", longSleep}})

	err := group.Signal(syscall.SIGTERM)
	if err != nil {
		t.Fatalf("signal: %v", err)
	}

	requireClosed(t, group.Done())

	if got, want := group.ExitCode(), signalExitBase+int(syscall.SIGTERM); got != want {
		t.Fatalf("exit code %d, want %d", got, want)
	}
}

func TestSignalAfterGroupGoneReportsESRCH(t *testing.T) {
	t.Parallel()

	group := start(t, Spec{Argv: []string{"true"}})

	stopWithin(t.Context(), t, group, stopGrace)

	err := group.Signal(syscall.SIGTERM)
	if !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("got %v, want ESRCH", err)
	}
}

//nolint:paralleltest // counts the process's goroutines, which parallel tests would change
func TestNoGoroutineRemainsAfterDone(t *testing.T) {
	before := runtime.NumGoroutine()

	group := start(t, Spec{Argv: []string{"true"}})

	requireClosed(t, group.Done())

	deadline := time.Now().Add(testTimeout)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines after Done, %d before Start", runtime.NumGoroutine(), before)
		}

		time.Sleep(pollEvery)
	}
}
