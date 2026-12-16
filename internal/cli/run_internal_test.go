package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	runTimeout = 10 * time.Second
	pollEvery  = 10 * time.Millisecond
	testGrace  = "--" + graceFlag + "=1s"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

type liveRun struct {
	t      *testing.T
	cancel context.CancelFunc
	exit   chan int
	lines  *bufio.Reader
	stderr *lockedBuffer
}

func startRun(t *testing.T, args ...string) *liveRun {
	t.Helper()

	return startRunWith(t, map[string]string{"PATH": os.Getenv("PATH")}, args...)
}

func startRunWith(t *testing.T, environ map[string]string, args ...string) *liveRun {
	t.Helper()

	return startLive(t, environ, func(ctx context.Context, process host) int { return run(ctx, args, process) })
}

func startLive(t *testing.T, environ map[string]string, main func(context.Context, host) int) *liveRun {
	t.Helper()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})

	err = reader.SetReadDeadline(time.Now().Add(runTimeout))
	if err != nil {
		t.Fatalf("set read deadline: %v", err)
	}

	stderr := new(lockedBuffer)
	process := testHost(t, false, environ, new(fakeServer).serve)
	process.stdout = writer
	process.stderr = stderr

	ctx, cancel := context.WithCancel(t.Context())
	live := &liveRun{t: t, cancel: cancel, exit: make(chan int, 1), lines: bufio.NewReader(reader), stderr: stderr}

	go func() {
		live.exit <- main(ctx, process)
	}()

	t.Cleanup(func() {
		cancel()
		live.wait()
	})

	return live
}

func (r *liveRun) line() string {
	r.t.Helper()

	line, err := r.lines.ReadString('\n')
	if err != nil {
		r.t.Fatalf("read stdout line: %v; stderr: %s", err, r.stderr)
	}

	return strings.TrimSuffix(line, "\n")
}

func (r *liveRun) wait() int {
	r.t.Helper()

	select {
	case exit := <-r.exit:
		r.exit <- exit

		return exit
	case <-time.After(runTimeout):
		r.t.Fatalf("laraveld run did not exit within %v", runTimeout)

		return 0
	}
}

func (r *liveRun) stop() int {
	r.t.Helper()

	r.cancel()

	return r.wait()
}

func requireGone(t *testing.T, pid int) {
	t.Helper()

	deadline := time.Now().Add(runTimeout)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d still exists after %v", pid, runTimeout)
		}

		time.Sleep(pollEvery)
	}
}

func TestRunCancelStopsTheWholeGroupAndExitsZero(t *testing.T) {
	t.Parallel()

	root, _ := laravelApp(t)
	live := startRun(t, "-C", root, "run", testGrace, "--",
		"sh", "-c", `sleep 300 & echo "$$ $! $(pwd -P) $LARAVELD"; wait`)

	fields := strings.Fields(live.line())
	if len(fields) != 4 {
		t.Fatalf("child printed %q, want leader pid, grandchild pid, working directory and marker", fields)
	}

	wantDir, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve %s: %v", root, err)
	}

	_, marker, _ := strings.Cut(childMarker, "=")
	if fields[2] != wantDir || fields[3] != marker {
		t.Fatalf("child ran in %s with marker %q, want %s and %q", fields[2], fields[3], wantDir, marker)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	for _, field := range fields[:2] {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("parse pid %q: %v", field, err)
		}

		requireGone(t, pid)
	}

	if !strings.Contains(live.stderr.String(), statusPrefix+"sh: "+string(supervise.Stopped)) {
		t.Fatalf("stderr %q has no stopped status line", live.stderr)
	}
}

func TestRunJSONEmitsOneObjectPerEventLine(t *testing.T) {
	t.Parallel()

	root, _ := laravelApp(t)
	live := startRun(t, "-C", root, "--json", "run", testGrace, "--name", "worker", "--",
		"sh", "-c", "echo child output; exec sleep 300")

	decode := func(line string) map[string]any {
		var event map[string]any

		err := json.Unmarshal([]byte(line), &event)
		if err != nil {
			t.Fatalf("stdout line %q is not one JSON object: %v", line, err)
		}

		return event
	}

	if event := decode(live.line()); event["event"] != string(supervise.Started) || event["name"] != "worker" {
		t.Fatalf("first event %v, want started of worker", event)
	}

	err := os.WriteFile(filepath.Join(root, "app", "Changed.php"), []byte("<?php\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	restarted := decode(live.line())
	if restarted["event"] != string(supervise.Restarted) || restarted["reason"] != string(supervise.ReasonChange) {
		t.Fatalf("event after a change %v, want a restart for the change", restarted)
	}

	deadline := time.Now().Add(runTimeout)
	for strings.Count(live.stderr.String(), "child output\n") != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("stderr %q does not have the stdout of both children", live.stderr)
		}

		time.Sleep(pollEvery)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if event := decode(live.line()); event["event"] != string(supervise.Stopped) {
		t.Fatalf("last event %v, want stopped", event)
	}
}

func TestRunUsageErrors(t *testing.T) {
	t.Parallel()

	root, _ := laravelApp(t)

	for _, args := range [][]string{
		{"run"},
		{"run", "--"},
		{"run", "sh", "-c", "true"},
		{"run", "sh", "--", "-c", "true"},
		{"run", "--" + noWatchFlag, "--" + watchFlag, "app", "--", "true"},
		{"run", "--" + graceFlag + "=-1s", "--", "true"},
	} {
		got, _ := runFake(t, append([]string{"-C", root}, args...)...)
		if got.exit != exitUsage {
			t.Errorf("%v: exit = %d, want %d; stderr = %s", args, got.exit, exitUsage, got.stderr)
		}
	}
}

func TestRunWatchSet(t *testing.T) {
	t.Parallel()

	defaults := watch.LaravelDefaults.Include
	cases := []struct {
		flags   runFlags
		envName string
		want    []string
	}{
		{flags: runFlags{watch: nil, noWatch: false, name: "", grace: 0}, envName: "", want: defaults},
		{
			flags:   runFlags{watch: nil, noWatch: false, name: "", grace: 0},
			envName: "staging",
			want:    append(slices.Clone(defaults), laravel.EnvOverlay("staging")),
		},
		{
			flags:   runFlags{watch: []string{"app"}, noWatch: false, name: "", grace: 0},
			envName: "staging",
			want:    []string{"app"},
		},
		{flags: runFlags{watch: nil, noWatch: true, name: "", grace: 0}, envName: "staging", want: nil},
	}

	for _, tc := range cases {
		if got := tc.flags.include(tc.envName); !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Errorf("%+v with --env %q watches %q, want %q", tc.flags, tc.envName, got, tc.want)
		}
	}

	if !slices.Equal(watch.LaravelDefaults.Include, defaults) || slices.Contains(defaults, laravel.EnvOverlay("staging")) {
		t.Fatalf("the default watch set was modified: %q", watch.LaravelDefaults.Include)
	}
}

func TestRunGivingUpFails(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("run: %w", supervise.ErrGaveUp)
	if got := classify(err); got.exit != exitFailure {
		t.Fatalf("exit for %v = %d, want %d", err, got.exit, exitFailure)
	}
}
