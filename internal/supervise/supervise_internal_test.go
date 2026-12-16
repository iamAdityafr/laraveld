//go:build unix

package supervise

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	testTimeout = 10 * time.Second
	pollEvery   = 10 * time.Millisecond
	testGrace   = time.Second
	testName    = "worker"
	crashCode   = 3
	sleepLong   = "exec sleep 300"
	eventBuffer = 64
	timerBuffer = 8
	killedCode  = 128 + int(syscall.SIGKILL)
)

func wantBackoffs() []time.Duration {
	return []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, maxBackoff}
}

type startFunc = func(ctx context.Context, stderr io.Writer) (*procgroup.Group, error)

type onChangeFunc = func(ctx context.Context, b watch.Batch, g *procgroup.Group) Action

type fakeTimer struct {
	delay time.Duration
	fire  chan time.Time
}

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers chan fakeTimer
}

func newFakeClock() *fakeClock {
	return &fakeClock{
		mu:     sync.Mutex{},
		now:    time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
		timers: make(chan fakeTimer, timerBuffer),
	}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

func (c *fakeClock) Timer(d time.Duration) (<-chan time.Time, func()) {
	timer := fakeTimer{delay: d, fire: make(chan time.Time, 1)}
	c.timers <- timer

	return timer.fire, func() {}
}

type runner struct {
	t        *testing.T
	clock    *fakeClock
	events   chan Event
	cancel   context.CancelFunc
	finished chan struct{}
	err      error
	restarts chan chan<- struct{}
}

func supervise(t *testing.T, start startFunc, changes <-chan watch.Batch, onChange onChangeFunc) *runner {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	events := make(chan Event, eventBuffer)

	sup := &runner{
		t:        t,
		clock:    newFakeClock(),
		events:   events,
		cancel:   cancel,
		finished: make(chan struct{}),
		err:      nil,
		restarts: make(chan chan<- struct{}),
	}

	proc := Process{
		Name:     testName,
		Start:    start,
		Stderr:   io.Discard,
		Changes:  changes,
		OnChange: onChange,
		Restarts: sup.restarts,
		Grace:    testGrace,
		Events:   func(event Event) { events <- event },
	}

	go func() {
		defer close(sup.finished)

		sup.err = run(ctx, proc, sup.clock)
	}()

	t.Cleanup(func() {
		cancel()
		requireClosed(t, sup.finished)
	})

	return sup
}

func shStart(script string, stdout io.Writer) startFunc {
	return func(_ context.Context, stderr io.Writer) (*procgroup.Group, error) {
		return procgroup.Start(procgroup.Spec{
			Argv:   []string{"sh", "-c", script},
			Dir:    "",
			Env:    nil,
			Stdout: stdout,
			Stderr: stderr,
		})
	}
}

func (sup *runner) next(want Kind) Event {
	sup.t.Helper()

	var event Event

	select {
	case event = <-sup.events:
	case <-time.After(testTimeout):
		sup.t.Fatalf("no %s event within %v", want, testTimeout)
	}

	if event.Kind != want {
		sup.t.Fatalf("event %s, want %s", event, want)
	}

	if event.Name != testName {
		sup.t.Fatalf("event name %q, want %q", event.Name, testName)
	}

	return event
}

func (sup *runner) restarted(reason Reason, previous Event) Event {
	sup.t.Helper()

	event := sup.next(Restarted)
	if event.Reason != reason {
		sup.t.Fatalf("restart reason %q, want %q", event.Reason, reason)
	}

	if event.PID == previous.PID {
		sup.t.Fatalf("restarted with pid %d, the same as before", event.PID)
	}

	return event
}

func (sup *runner) timer(want time.Duration) fakeTimer {
	sup.t.Helper()

	var timer fakeTimer

	select {
	case timer = <-sup.clock.timers:
	case <-time.After(testTimeout):
		sup.t.Fatalf("no timer of %v within %v", want, testTimeout)
	}

	if timer.delay != want {
		sup.t.Fatalf("timer of %v, want %v", timer.delay, want)
	}

	return timer
}

func (sup *runner) fire(want time.Duration) {
	sup.t.Helper()

	timer := sup.timer(want)
	sup.clock.advance(want)
	timer.fire <- sup.clock.Now()
}

func (sup *runner) requireNoTimer() {
	sup.t.Helper()

	select {
	case timer := <-sup.clock.timers:
		sup.t.Fatalf("unexpected timer of %v", timer.delay)
	default:
	}
}

func (sup *runner) result() error {
	sup.t.Helper()

	requireClosed(sup.t, sup.finished)

	return sup.err
}

func (sup *runner) stop(running Event) {
	sup.t.Helper()

	sup.cancel()

	stopped := sup.next(Stopped)
	if stopped.PID != running.PID {
		sup.t.Fatalf("stopped pid %d, want %d", stopped.PID, running.PID)
	}

	err := sup.result()
	if err != nil {
		sup.t.Fatalf("run after cancel: %v", err)
	}

	requireGone(sup.t, running.PID)
}

func (sup *runner) crash(previous Event, crashes int, delay time.Duration) Event {
	sup.t.Helper()

	sup.requireExit(crashCode)

	backoff := sup.next(Backoff)
	if backoff.Crashes != crashes || time.Duration(backoff.Delay) != delay {
		sup.t.Fatalf("backoff after crash %d: %s, want crashes=%d delay=%v", crashes, backoff, crashes, delay)
	}

	sup.fire(delay)

	return sup.restarted(ReasonRetry, previous)
}

func (sup *runner) crashUntilGaveUp(started Event) Event {
	sup.t.Helper()

	running := started
	for crash, delay := range wantBackoffs()[:maxCrashes-1] {
		running = sup.crash(running, crash+1, delay)
	}

	sup.requireExit(crashCode)

	gaveUp := sup.next(GaveUp)
	if gaveUp.Exit == nil || gaveUp.Code != crashCode || gaveUp.Crashes != maxCrashes {
		sup.t.Fatalf("gave up with %s, want exit code %d after %d crashes", gaveUp, crashCode, maxCrashes)
	}

	sup.requireNoTimer()

	return gaveUp
}

func (sup *runner) requireExit(code int) Event {
	sup.t.Helper()

	exited := sup.next(Exited)
	if exited.Exit == nil || exited.Code != code {
		sup.t.Fatalf("exited with %s, want exit code %d", exited, code)
	}

	return exited
}

func batch(paths ...string) watch.Batch {
	return watch.Batch{Paths: paths, At: time.Time{}, Err: nil}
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

func lineReader(t *testing.T) (*bufio.Reader, *os.File) {
	t.Helper()

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() {
		_ = reader.Close()
		_ = writer.Close()
	})

	deadlineErr := reader.SetReadDeadline(time.Now().Add(testTimeout))
	if deadlineErr != nil {
		t.Fatalf("set read deadline: %v", deadlineErr)
	}

	return bufio.NewReader(reader), writer
}

func readLine(t *testing.T, reader *bufio.Reader) string {
	t.Helper()

	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read line from child: %v", err)
	}

	return strings.TrimSpace(line)
}

func TestChangeRestartsWithNewPID(t *testing.T) {
	t.Parallel()

	changes := make(chan watch.Batch, 1)
	sup := supervise(t, shStart(sleepLong, nil), changes, nil)

	started := sup.next(Started)

	paths := []string{"app/a.php", "app/b.php", "app/c.php", "app/d.php", "app/e.php", "app/f.php"}
	changes <- batch(paths...)

	restarted := sup.restarted(ReasonChange, started)
	if !slices.Equal(restarted.Paths, paths[:maxReportedPaths]) {
		t.Fatalf("restart paths %q, want %q", restarted.Paths, paths[:maxReportedPaths])
	}

	requireGone(t, started.PID)
	sup.stop(restarted)
}

func (sup *runner) requestRestart() <-chan struct{} {
	sup.t.Helper()

	done := make(chan struct{})

	select {
	case sup.restarts <- done:
	case <-time.After(testTimeout):
		sup.t.Fatalf("restart request not taken within %v", testTimeout)
	}

	return done
}

func TestARestartRequestRestartsAndIsAnsweredOnceStarted(t *testing.T) {
	t.Parallel()

	sup := supervise(t, shStart(sleepLong, nil), nil, nil)

	started := sup.next(Started)
	done := sup.requestRestart()
	restarted := sup.restarted(ReasonRequest, started)

	requireClosed(t, done)
	requireGone(t, started.PID)
	sup.stop(restarted)
}

func TestARestartRequestStartsAProcessThatGaveUp(t *testing.T) {
	t.Parallel()

	changes := make(chan watch.Batch, 1)
	sup := supervise(t, shStart("exit "+strconv.Itoa(crashCode), nil), changes, nil)

	gaveUp := sup.crashUntilGaveUp(sup.next(Started))
	done := sup.requestRestart()

	sup.restarted(ReasonRequest, gaveUp)
	requireClosed(t, done)
}

func TestChangeDuringSlowStopRestartsOnceMore(t *testing.T) {
	t.Parallel()

	reader, writer := lineReader(t)
	changes := make(chan watch.Batch, 1)

	var asked atomic.Int32

	onChange := func(context.Context, watch.Batch, *procgroup.Group) Action {
		asked.Add(1)

		return Restart
	}

	script := "trap 'echo term' TERM; echo ready; while :; do sleep 0.05; done"
	sup := supervise(t, shStart(script, writer), changes, onChange)

	started := sup.next(Started)

	if got := readLine(t, reader); got != "ready" {
		t.Fatalf("child printed %q, want ready", got)
	}

	changes <- batch("app/first.php")

	if got := readLine(t, reader); got != "term" {
		t.Fatalf("child printed %q, want term", got)
	}

	changes <- batch("app/second.php")

	first := sup.restarted(ReasonChange, started)
	second := sup.restarted(ReasonChange, first)

	if !slices.Equal(second.Paths, []string{"app/second.php"}) {
		t.Fatalf("second restart paths %q, want app/second.php", second.Paths)
	}

	sup.stop(second)

	if got := asked.Load(); got != 2 {
		t.Fatalf("OnChange asked %d times, want 2", got)
	}
}

func TestIgnoreKeepsTheProcessRunning(t *testing.T) {
	t.Parallel()

	changes := make(chan watch.Batch, 1)
	asked := make(chan int, 1)

	onChange := func(_ context.Context, _ watch.Batch, group *procgroup.Group) Action {
		asked <- group.PID()

		return Ignore
	}

	sup := supervise(t, shStart(sleepLong, nil), changes, onChange)

	started := sup.next(Started)

	changes <- batch("app/a.php")

	select {
	case pid := <-asked:
		if pid != started.PID {
			t.Fatalf("OnChange got pid %d, want %d", pid, started.PID)
		}
	case <-time.After(testTimeout):
		t.Fatalf("OnChange not asked within %v", testTimeout)
	}

	sup.stop(started)
}

func TestCrashLoopBacksOffGivesUpAndRestartsOnChange(t *testing.T) {
	t.Parallel()

	const printed = 25

	script := fmt.Sprintf(
		`i=1; while [ $i -le %d ]; do echo "line$i" >&2; i=$((i+1)); done; exit %d`, printed, crashCode,
	)
	changes := make(chan watch.Batch, 1)
	sup := supervise(t, shStart(script, nil), changes, nil)

	gaveUp := sup.crashUntilGaveUp(sup.next(Started))

	want := make([]string, 0, stderrLines)
	for i := printed - stderrLines + 1; i <= printed; i++ {
		want = append(want, "line"+strconv.Itoa(i))
	}

	if !slices.Equal(gaveUp.Stderr, want) {
		t.Fatalf("gave up with stderr %q, want %q", gaveUp.Stderr, want)
	}

	changes <- batch("app/fixed.php")

	restarted := sup.restarted(ReasonChange, gaveUp)
	sup.crash(restarted, 1, time.Second)
	sup.requireExit(crashCode)
	sup.next(Backoff)
	sup.timer(2 * time.Second)

	sup.cancel()
	sup.next(Stopped)

	err := sup.result()
	if err != nil {
		t.Fatalf("run after cancel: %v", err)
	}
}

func TestCrashLoopWithoutWatchingReturnsErrGaveUp(t *testing.T) {
	t.Parallel()

	sup := supervise(t, shStart("exit "+strconv.Itoa(crashCode), nil), nil, nil)

	sup.crashUntilGaveUp(sup.next(Started))
	sup.next(Stopped)

	err := sup.result()
	if !errors.Is(err, ErrGaveUp) {
		t.Fatalf("run returned %v, want %v", err, ErrGaveUp)
	}
}

func TestHealthyExitRestartsAtOnceAndResetsCrashes(t *testing.T) {
	t.Parallel()

	sup := supervise(t, shStart(sleepLong, nil), nil, nil)

	started := sup.next(Started)
	kill(t, started.PID)
	sup.requireExit(killedCode)

	if backoff := sup.next(Backoff); backoff.Crashes != 1 {
		t.Fatalf("backoff %s, want crashes=1", backoff)
	}

	sup.fire(time.Second)
	retried := sup.restarted(ReasonRetry, started)

	sup.clock.advance(healthyUptime)
	kill(t, retried.PID)

	exited := sup.requireExit(killedCode)
	if time.Duration(exited.Uptime) != healthyUptime {
		t.Fatalf("uptime %v, want %v", exited.Uptime, healthyUptime)
	}

	restarted := sup.restarted(ReasonExit, retried)
	sup.requireNoTimer()

	kill(t, restarted.PID)
	sup.requireExit(killedCode)

	if backoff := sup.next(Backoff); backoff.Crashes != 1 || time.Duration(backoff.Delay) != time.Second {
		t.Fatalf("backoff %s, want crashes=1 delay=1s", backoff)
	}

	sup.timer(time.Second)
	sup.cancel()
	sup.next(Stopped)

	err := sup.result()
	if err != nil {
		t.Fatalf("run after cancel: %v", err)
	}
}

func TestCancelStopsTheWholeGroup(t *testing.T) {
	t.Parallel()

	reader, writer := lineReader(t)
	sup := supervise(t, shStart("sleep 300 & echo $!; wait", writer), nil, nil)

	started := sup.next(Started)

	grandchild, err := strconv.Atoi(readLine(t, reader))
	if err != nil {
		t.Fatalf("parse grandchild pid: %v", err)
	}

	sup.stop(started)
	requireGone(t, grandchild)
}

func TestWatchErrorStopsTheGroupAndIsReturned(t *testing.T) {
	t.Parallel()

	changes := make(chan watch.Batch, 1)
	sup := supervise(t, shStart(sleepLong, nil), changes, nil)

	started := sup.next(Started)

	watchErr := errors.New("inotify gone")
	changes <- watch.Batch{Paths: nil, At: time.Time{}, Err: watchErr}

	if stopped := sup.next(Stopped); stopped.PID != started.PID {
		t.Fatalf("stopped pid %d, want %d", stopped.PID, started.PID)
	}

	err := sup.result()
	if !errors.Is(err, watchErr) {
		t.Fatalf("run returned %v, want %v", err, watchErr)
	}

	requireGone(t, started.PID)
}

func TestStartErrorIsReturned(t *testing.T) {
	t.Parallel()

	startErr := errors.New("no php")
	start := func(context.Context, io.Writer) (*procgroup.Group, error) { return nil, startErr }

	sup := supervise(t, start, nil, nil)

	if stopped := sup.next(Stopped); stopped.PID != 0 {
		t.Fatalf("stopped pid %d, want none", stopped.PID)
	}

	err := sup.result()
	if !errors.Is(err, startErr) {
		t.Fatalf("run returned %v, want %v", err, startErr)
	}
}

func TestRunRejectsMissingStart(t *testing.T) {
	t.Parallel()

	err := Run(t.Context(), Process{
		Name:     testName,
		Start:    nil,
		Stderr:   nil,
		Changes:  nil,
		OnChange: nil,
		Restarts: nil,
		Grace:    0,
		Events:   nil,
	})
	if !errors.Is(err, errNoStart) {
		t.Fatalf("run returned %v, want %v", err, errNoStart)
	}
}

func TestBackoffDelayDoublesUpToTheCap(t *testing.T) {
	t.Parallel()

	for i, delay := range wantBackoffs() {
		if got := backoffDelay(i + 1); got != delay {
			t.Fatalf("backoff after %d crashes %v, want %v", i+1, got, delay)
		}
	}
}

func kill(t *testing.T, pid int) {
	t.Helper()

	err := syscall.Kill(pid, syscall.SIGKILL)
	if err != nil {
		t.Fatalf("kill %d: %v", pid, err)
	}
}
