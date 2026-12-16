package cli

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
)

const (
	partA      = "alpha"
	partB      = "beta"
	partOutput = "hello from the part"
)

func stackApp(t *testing.T, composerLock string) fakeApp {
	t.Helper()

	app := newFakePHPApp(t, composerLock)
	part := func(name string) string {
		command, err := json.Marshal(devconfig.Command{"sh", "-c", "echo " + partOutput + "; exec sleep 300"})
		if err != nil {
			t.Fatal(err)
		}

		return `"` + name + `": {"run": ` + string(command) + `}`
	}

	app.touch(t, devconfig.FileName, `{"processes": {`+part(partA)+`, `+part(partB)+`}}`)
	app.environ[runtime.StateHomeEnv] = shortTempDir(t)
	app.environ[serve.PortVar] = strconv.Itoa(freePort(t))

	return app
}

func (a fakeApp) up(t *testing.T, args ...string) *liveRun {
	t.Helper()

	return startRunWith(t, a.environ, append([]string{"-C", a.root, upName}, args...)...)
}

func awaitEvents(t *testing.T, live *liveRun, kind supervise.Kind, names ...string) map[string]eventLine {
	t.Helper()

	seen := map[string]eventLine{}

	for len(seen) < len(names) {
		event := nextEvent(t, live)
		if event.Event == supervise.Restarted && event.Name != names[0] {
			t.Fatalf("%s restarted while waiting for %s %v; stderr: %s", event.Name, kind, names, live.stderr)
		}

		if event.Event == kind {
			seen[event.Name] = event
		}
	}

	return seen
}

func TestUpStartsEveryPartAndRestartsOnlyTheOneThatDied(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--json")

	started := awaitEvents(t, live, supervise.Started, serveName, partA, partB)
	awaitStderr(t, live, partA+strings.Repeat(" ", len(programName)-len(partA))+" | "+partOutput)

	err := syscall.Kill(started[partA].PID, syscall.SIGKILL)
	if err != nil {
		t.Fatal(err)
	}

	restarted := awaitEvents(t, live, supervise.Restarted, partA)

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	for _, event := range []eventLine{started[serveName], started[partB], restarted[partA]} {
		requireGone(t, event.PID)
	}
}

func awaitStderr(t *testing.T, live *liveRun, want string) {
	t.Helper()

	deadline := time.Now().Add(runTimeout)
	for !strings.Contains(live.stderr.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("stderr %q lacks %q after %v", live.stderr, want, runTimeout)
		}

		time.Sleep(pollEvery)
	}
}

func TestUpPrefixesChildOutputOnStdout(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--"+onlyFlag, partB)

	want := partB + strings.Repeat(" ", len(programName)-len(partB)) + " | " + partOutput
	if line := live.line(); line != want {
		t.Fatalf("stdout line %q, want %q", line, want)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if !strings.Contains(live.stderr.String(), programName+" | "+partB+": "+string(supervise.Stopped)) {
		t.Fatalf("stderr %q lacks the stop line of %s", live.stderr, partB)
	}
}

func TestASecondUpIsRefusedWhileTheFirstRuns(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)
	live := app.up(t, "--json", "--"+onlyFlag, partA)
	awaitEvents(t, live, supervise.Started, partA)

	got := runWith(t, testHost(t, false, app.environ, new(fakeServer).serve), "-C", app.root, upName)
	if got.exit != exitFailure || !strings.Contains(got.stderr, "pid "+strconv.Itoa(os.Getpid())) ||
		!strings.Contains(got.stderr, programName+" "+statusName) {
		t.Fatalf("exit = %d, stderr = %q; want %d naming the first up's pid and %s", got.exit, got.stderr,
			exitFailure, statusName)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}
}

func TestUpPortClashFailsBeforeAnyProcessStarts(t *testing.T) {
	t.Parallel()

	app := stackApp(t, reverbLockJSON)

	got := runWith(t, testHost(t, false, app.environ, new(fakeServer).serve), "-C", app.root, upName)
	if got.exit != exitFailure || !strings.Contains(got.stderr, errPortClash.Error()) {
		t.Fatalf("exit = %d, stderr = %q; want %d and a port clash", got.exit, got.stderr, exitFailure)
	}

	if _, err := os.Stat(app.log); err == nil {
		t.Fatalf("a server was started: %q", app.logLines(t))
	}
}

func TestUpUnknownPartIsNotFoundWithTheList(t *testing.T) {
	t.Parallel()

	app := stackApp(t, plainLockJSON)

	got := runWith(t, testHost(t, false, app.environ, new(fakeServer).serve), "-C", app.root, upName,
		"--"+exceptFlag, "nope")
	if got.exit != exitNotFound || !strings.Contains(got.stderr, stack.ErrUnknownPart.Error()) ||
		!strings.Contains(got.stderr, strings.Join([]string{serveName, partA, partB}, ", ")) {
		t.Fatalf("exit = %d, stderr = %q; want %d and the parts", got.exit, got.stderr, exitNotFound)
	}
}

func TestEscalateStopsThenKills(t *testing.T) {
	t.Parallel()

	signals := make(chan os.Signal, signalBuffer)
	done := make(chan struct{})
	steps := make(chan string, signalBuffer)
	finished := make(chan struct{})

	go func() {
		escalate(signals, done, func() { steps <- "stop" }, func() { steps <- "kill" })
		close(finished)
	}()

	signals <- syscall.SIGTERM
	if step := <-steps; step != "stop" {
		t.Fatalf("first signal ran %s, want stop", step)
	}

	signals <- syscall.SIGINT
	if step := <-steps; step != "kill" {
		t.Fatalf("second signal ran %s, want kill", step)
	}

	<-finished
	close(done)
}

func TestEscalateEndsWhenTheCommandIsDone(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	finished := make(chan struct{})

	go func() {
		escalate(make(chan os.Signal), done, func() { t.Error("a step ran without a signal") })
		close(finished)
	}()

	close(done)
	<-finished
}

func TestGroupSetKillsEveryLiveGroupAndRefusesNewOnes(t *testing.T) {
	t.Parallel()

	groups := newGroupSet()
	spec := childSpec(&Env{process: testHost(t, false, nil, nil), dir: "", envName: "", json: false, plain: false,
		quiet: false}, t.TempDir(), []string{"sleep", "300"}, nil)

	group, err := groups.start(spec)
	if err != nil {
		t.Fatal(err)
	}

	err = groups.kill()
	if err != nil {
		t.Fatal(err)
	}

	if code := group.ExitCode(); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("exit code %d, want killed", code)
	}

	if _, err := groups.start(spec); err == nil {
		t.Fatal("a group started after kill")
	}

}
