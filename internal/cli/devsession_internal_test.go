package cli

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const pidOfNoProcess = 1 << 30

func (a fakeApp) run(t *testing.T, args ...string) runResult {
	t.Helper()

	return runWith(t, testHost(t, false, a.environ, new(fakeServer).serve), append([]string{"-C", a.root}, args...)...)
}

func (a fakeApp) runtimeDir(t *testing.T) string {
	t.Helper()

	dir, err := runtime.Dir(a.environ[runtime.StateHomeEnv], a.root)
	if err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestWhatAKilledUpLeftIsNotRunningAndTheNextUpStarts(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	dir := app.runtimeDir(t)
	left, err := json.Marshal(runtime.State{
		Root:      app.root,
		PID:       pidOfNoProcess,
		Command:   upName,
		StartedAt: time.Now().UTC(),
		Parts:     []runtime.Part{{Name: partA, State: runtime.PhaseRunning, PID: pidOfNoProcess}},
	})
	if err != nil {
		t.Fatal(err)
	}

	testfs.Mkdir(t, dir)
	testfs.Write(t, filepath.Join(dir, "state."+strconv.Itoa(pidOfNoProcess)+".json"), string(left))

	if got := app.run(t, statusName); got.exit != exitNotFound {
		t.Fatalf("status exit = %d, want %d; stderr: %s", got.exit, exitNotFound, got.stderr)
	}

	live := app.up(t, "--json", "--"+onlyFlag, partA)
	awaitEvents(t, live, supervise.Started, partA)

	if got := app.run(t, statusName); got.exit != exitOK || !strings.Contains(got.stdout, partA) {
		t.Fatalf("status exit = %d, stdout = %q, want %d listing %s; stderr: %s", got.exit, got.stdout, exitOK,
			partA, got.stderr)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the runtime dir is left after a clean exit: %v", err)
	}
}

func TestRestartServeRestartsOnlyServe(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--json")
	started := awaitEvents(t, live, supervise.Started, serveName, partA, partB)

	got := app.run(t, "--json", restartName, serveName)
	if got.exit != exitOK {
		t.Fatalf("restart exit = %d, want %d; stderr: %s", got.exit, exitOK, got.stderr)
	}

	var parts []runtime.Part

	err := json.Unmarshal([]byte(got.stdout), &parts)
	if err != nil || len(parts) != 1 || parts[0].Name != serveName || parts[0].State != runtime.PhaseRunning ||
		parts[0].PID == started[serveName].PID {
		t.Fatalf("restart printed %q (%v), want %s running with a new pid", got.stdout, err, serveName)
	}

	restarted := awaitEvents(t, live, supervise.Restarted, serveName)
	if restarted[serveName].Why != supervise.ReasonRequest {
		t.Fatalf("restart reason %q, want %q", restarted[serveName].Why, supervise.ReasonRequest)
	}

	got = app.run(t, restartName, "nope")
	if got.exit != exitNotFound || !strings.Contains(got.stderr, partA) {
		t.Fatalf("restart nope exit = %d, stderr = %q; want %d listing the parts", got.exit, got.stderr, exitNotFound)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}

func TestStatusWaitsForTheServerToAcceptConnections(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--json", "--"+onlyFlag, serveName)
	awaitEvents(t, live, supervise.Started, serveName)

	if got := app.run(t, statusName, "--"+waitFlag, "--"+timeoutFlag, "300ms"); got.exit != exitTimeout {
		t.Fatalf("status --wait exit = %d, want %d while nothing listens; stderr: %s", got.exit, exitTimeout, got.stderr)
	}

	go func() {
		time.Sleep(300 * time.Millisecond)

		listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp",
			net.JoinHostPort(defaultHost, app.environ[serve.PortVar]))
		if err != nil {
			t.Error(err)

			return
		}

		t.Cleanup(func() { _ = listener.Close() })
	}()

	if got := app.run(t, statusName, "--"+waitFlag); got.exit != exitOK {
		t.Fatalf("status --wait exit = %d, want %d once the port opens; stderr: %s", got.exit, exitOK, got.stderr)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if got := app.run(t, statusName); got.exit != exitNotFound {
		t.Fatalf("status exit = %d after stop, want %d", got.exit, exitNotFound)
	}
}

func TestStopEndsTheRunningUp(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--json", "--"+onlyFlag, partA)
	awaitEvents(t, live, supervise.Started, partA)

	if got := app.run(t, stopName); got.exit != exitOK {
		t.Fatalf("stop exit = %d, want %d; stderr: %s", got.exit, exitOK, got.stderr)
	}

	if exit := live.wait(); exit != exitOK {
		t.Fatalf("up exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}

func TestLogsShowEachPartsOutput(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)

	if got := app.run(t, logsName); got.exit != exitNotFound {
		t.Fatalf("logs exit = %d with nothing run, want %d", got.exit, exitNotFound)
	}

	live := app.up(t, "--json", "--"+onlyFlag, partA+","+partB)
	awaitEvents(t, live, supervise.Started, partA, partB)
	for _, name := range []string{partA, partB} {
		awaitStderr(t, live, name+strings.Repeat(" ", len(programName)-len(name))+" | "+partOutput)
	}

	got := app.run(t, logsName)
	if got.exit != exitOK || !strings.Contains(got.stdout, stack.Prefixed(partA, partOutput)+"\n") ||
		!strings.Contains(got.stdout, stack.Prefixed(partB, partOutput)+"\n") {
		t.Fatalf("logs exit = %d, stdout = %q; want both parts' output", got.exit, got.stdout)
	}

	got = app.run(t, logsName, partA)
	if got.exit != exitOK || got.stdout != partOutput+"\n" {
		t.Fatalf("logs %s exit = %d, stdout = %q; want its output alone", partA, got.exit, got.stdout)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}
