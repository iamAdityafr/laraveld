package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
)

const (
	devTestPart  = "serve"
	devTestQueue = "queue:default"
	devTestLine  = "listening"
)

func devTestDir(t *testing.T) string {
	t.Helper()

	dir, err := os.MkdirTemp("", "ld")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})

	return filepath.Join(dir, "app")
}

func openDevSession(t *testing.T, dir string, parts ...runtime.Part) *runtime.Session {
	t.Helper()

	session, err := runtime.Open(t.Context(), dir, runtime.State{
		Root:      "/app",
		PID:       os.Getpid(),
		Command:   "up",
		StartedAt: time.Now().UTC(),
		Parts:     parts,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Error(err)
		}
	})

	return session
}

func resultText(t *testing.T, result toolResult) string {
	t.Helper()

	if len(result.Content) != 1 {
		t.Fatalf("result has %d blocks, want 1", len(result.Content))
	}

	return result.Content[0].Text
}

func TestDevStatusWithNothingRunningSaysHowToStart(t *testing.T) {
	t.Parallel()

	result, err := devStatusOf(ctxWithFormat(t.Context(), formatJSON), devTestDir(t), "/app")
	if err != nil {
		t.Fatal(err)
	}

	var got stoppedStack

	err = json.Unmarshal([]byte(resultText(t, result)), &got)
	if err != nil || got.Running || got.Start != `laraveld -C "/app" up` {
		t.Fatalf("dev_status = %s (%v), want running false and the start command", resultText(t, result), err)
	}
}

func TestDevStatusReportsEveryRunningPart(t *testing.T) {
	t.Parallel()

	dir := devTestDir(t)
	session := openDevSession(t, dir,
		runtime.Part{Name: devTestPart, State: runtime.PhaseStarting, Port: 8000, Host: "127.0.0.1"})

	err := session.State().Update(devTestPart, func(part runtime.Part) runtime.Part { return part.Start(42) })
	if err != nil {
		t.Fatal(err)
	}

	result, err := devStatusOf(ctxWithFormat(t.Context(), formatJSON), dir, "/app")
	if err != nil {
		t.Fatal(err)
	}

	var got runtime.Status

	err = json.Unmarshal([]byte(resultText(t, result)), &got)
	if err != nil || !got.Running || len(got.Parts()) != 1 {
		t.Fatalf("dev_status = %s (%v), want one running part", resultText(t, result), err)
	}

	if part := got.Parts()[0]; part.Name != devTestPart || part.State != runtime.PhaseRunning || part.PID != 42 ||
		part.Port != 8000 {
		t.Fatalf("part %+v, want %s running as pid 42 on 8000", part, devTestPart)
	}
}

func TestDevRestartWithNothingRunningIsAToolError(t *testing.T) {
	t.Parallel()

	result, err := devRestartOf(t.Context(), devTestDir(t), "/app", []string{devTestPart})
	if err != nil || !result.IsError || !strings.Contains(resultText(t, result), "laraveld") {
		t.Fatalf("dev_restart = %+v, %v; want a tool error naming the start command", result, err)
	}
}

func TestDevLogShowsEachPartPrefixedOrOneAlone(t *testing.T) {
	t.Parallel()

	dir := devTestDir(t)
	session := openDevSession(t, dir,
		runtime.Part{Name: devTestPart, State: runtime.PhaseStarting},
		runtime.Part{Name: devTestQueue, State: runtime.PhaseStarting})

	for name, log := range session.Logs() {
		_, err := io.WriteString(log, name+" "+devTestLine+"\n")
		if err != nil {
			t.Fatal(err)
		}
	}

	result, err := devLog(dir, map[string]any{})
	if err != nil || resultText(t, result) != stack.Prefixed(devTestQueue, devTestQueue+" "+devTestLine)+"\n"+
		stack.Prefixed(devTestPart, devTestPart+" "+devTestLine) {
		t.Fatalf("logs source=dev = %q, %v", resultText(t, result), err)
	}

	result, err = devLog(dir, map[string]any{devLogNameKey: devTestPart})
	if err != nil || resultText(t, result) != devTestPart+" "+devTestLine {
		t.Fatalf("logs source=dev name=%s = %q, %v", devTestPart, resultText(t, result), err)
	}

	result, err = devLog(dir, map[string]any{devLogNameKey: "nope"})
	if err != nil || !result.IsError {
		t.Fatalf("logs source=dev name=nope = %+v, %v; want a tool error", result, err)
	}
}

func TestQueueWorkersCheck(t *testing.T) {
	t.Parallel()

	running := runtime.Status{Root: "/app", Running: true, Commands: []runtime.State{{
		Root: "/app", PID: 1, Command: "up", StartedAt: time.Time{},
		Parts: []runtime.Part{{Name: devTestQueue, State: runtime.PhaseRunning}},
	}}}
	stopped := runtime.Status{Root: "/app", Running: false, Commands: nil}
	unread := func(context.Context) (queueBacklog, error) {
		t.Error("the backlog was read while a worker group runs")

		return queueBacklog{}, nil
	}
	backlog := func(pending int64, err error) backlogReader {
		return func(context.Context) (queueBacklog, error) {
			return queueBacklog{connection: "redis", pending: pending}, err
		}
	}

	cases := []struct {
		name   string
		status runtime.Status
		read   backlogReader
		want   string
	}{
		{name: "a group runs", status: running, read: unread, want: statusOK},
		{name: "jobs wait for no worker", status: stopped, read: backlog(3, nil), want: statusWarn},
		{name: "nothing waits", status: stopped, read: backlog(0, nil), want: statusOK},
		{name: "the queue is unreadable", status: stopped, read: backlog(0, errors.New("sync driver")), want: statusSkip},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := queueWorkersCheck(t.Context(), tc.status, tc.read); got.Status != tc.want {
				t.Fatalf("check %+v, want status %s", got, tc.want)
			}
		})
	}
}
