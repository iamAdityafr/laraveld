//go:build unix

package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
)

const (
	testGroupName = "default"
	testPollEvery = 5 * time.Second
	sigtermExit   = 143
)

var errProbeDown = errors.New("probe down")

func testConnection(driver Driver) Connection {
	spec, ok := specOf(driver)
	if !ok {
		panic("unsupported test driver " + driver)
	}

	return Connection{
		name:   "conn",
		driver: driver,
		queue:  testQueue,
		config: nil,
		cut:    cutoffs{retryAfter: defaultRetryAfter, staleAfter: staleAfter},
		spec:   spec,
	}
}

func newTestGroup(t *testing.T, conn Connection, edits ...func(*devconfig.Group)) Group {
	t.Helper()

	cfg := devconfig.DefaultGroup()
	for _, edit := range edits {
		edit(&cfg)
	}

	group, err := NewGroup(testGroupName, cfg, conn)
	if err != nil {
		t.Fatalf("NewGroup: %v", err)
	}

	return group
}

func TestTarget(t *testing.T) {
	t.Parallel()

	group := newTestGroup(t, testConnection(DriverRedis), maxThree)
	floor := newTestGroup(t, testConnection(DriverRedis), maxThree, func(g *devconfig.Group) { g.Min = 1 })

	cases := []struct {
		name  string
		d     Totals
		live  int
		group Group
		want  int
	}{
		{name: "empty", d: Totals{Pending: 0, Reserved: 0, Delayed: 0}, live: 0, group: group, want: 0},
		{name: "empty keeps min", d: Totals{Pending: 0, Reserved: 0, Delayed: 0}, live: 0, group: floor, want: 1},
		{name: "one job", d: Totals{Pending: 1, Reserved: 0, Delayed: 0}, live: 0, group: group, want: 1},
		{name: "exactly one worker's worth", d: Totals{Pending: 10, Reserved: 0, Delayed: 0}, live: 0, group: group, want: 1},
		{name: "rounds up", d: Totals{Pending: 11, Reserved: 0, Delayed: 0}, live: 0, group: group, want: 2},
		{name: "large backlog clamps to max", d: Totals{Pending: 1_000_000, Reserved: 0, Delayed: 0}, live: 0, group: group, want: 3},
		{name: "delayed jobs alone want nothing", d: Totals{Pending: 0, Reserved: 0, Delayed: 50}, live: 0, group: group, want: 0},
		{name: "in flight keeps live workers", d: Totals{Pending: 0, Reserved: 2, Delayed: 0}, live: 3, group: group, want: 2},
		{name: "in flight keeps no more than live", d: Totals{Pending: 0, Reserved: 5, Delayed: 0}, live: 1, group: group, want: 1},
		{name: "in flight never adds a worker", d: Totals{Pending: 0, Reserved: 2, Delayed: 0}, live: 0, group: group, want: 0},
		{name: "in flight above pending", d: Totals{Pending: 1, Reserved: 3, Delayed: 0}, live: 3, group: group, want: 3},
		{name: "in flight clamped to max", d: Totals{Pending: 0, Reserved: 9, Delayed: 0}, live: 9, group: group, want: 3},
	}

	for _, tc := range cases {
		if got := Target(tc.d, tc.live, tc.group); got != tc.want {
			t.Errorf("%s: Target(%+v, %d) = %d, want %d", tc.name, tc.d, tc.live, got, tc.want)
		}
	}
}

func TestNewGroupRejectsInvalidSettings(t *testing.T) {
	t.Parallel()

	half := devconfig.Duration(1500 * time.Millisecond)
	cfg := devconfig.DefaultGroup()
	cfg.Min, cfg.Max, cfg.JobsPerWorker, cfg.Sleep = 2, 1, 0, half
	cfg.Queues = []string{"a,b"}

	_, err := NewGroup(testGroupName, cfg, testConnection(DriverRedis))

	var cfgErr *devconfig.Error
	if !errors.Is(err, errInvalidGroup) || !errors.As(err, &cfgErr) || !errors.Is(err, errFractionalSeconds) ||
		!errors.Is(err, errQueueName) {
		t.Fatalf("NewGroup = %v, want every problem reported", err)
	}

	for _, key := range []string{"/jobs_per_worker", "sleep", `"a,b"`, `"` + testGroupName + `"`} {
		if !strings.Contains(err.Error(), key) {
			t.Errorf("error %q does not name %s", err, key)
		}
	}
}

func TestNewGroupDefaults(t *testing.T) {
	t.Parallel()

	redis := newTestGroup(t, testConnection(DriverRedis))
	if !slices.Equal(redis.Queues(), []string{testQueue}) || redis.maxTime != 0 {
		t.Errorf("redis group queues %q, max time %d; want the connection's queue and none", redis.Queues(), redis.maxTime)
	}

	database := newTestGroup(t, testConnection(DriverDatabase))
	if database.maxTime != databaseMaxTime {
		t.Errorf("database group max time %d, want %d", database.maxTime, databaseMaxTime)
	}

	explicit := devconfig.Duration(0)
	none := newTestGroup(t, testConnection(DriverDatabase), func(g *devconfig.Group) { g.MaxTime = &explicit })

	if none.maxTime != 0 {
		t.Errorf("database group with max_time 0s has max time %d, want 0", none.maxTime)
	}
}

type fakeProc struct {
	pid      int
	done     chan struct{}
	code     int
	signals  []syscall.Signal
	stopped  bool
	finished bool
}

func (f *fakeProc) PID() int              { return f.pid }
func (f *fakeProc) Done() <-chan struct{} { return f.done }
func (f *fakeProc) ExitCode() int         { <-f.done; return f.code }
func (f *fakeProc) Err() error            { <-f.done; return nil }

func (f *fakeProc) Signal(sig syscall.Signal) error {
	f.signals = append(f.signals, sig)

	return nil
}

func (f *fakeProc) Stop(context.Context, time.Duration) error {
	f.stopped = true
	f.exit(sigtermExit)

	return nil
}

func (f *fakeProc) exit(code int) {
	if f.finished {
		return
	}

	f.code, f.finished = code, true
	close(f.done)
}

type harness struct {
	t      *testing.T
	now    time.Time
	procs  []*fakeProc
	argvs  [][]string
	events []Event
	scaler *Scaler
}

func newHarness(t *testing.T, group Group) *harness {
	t.Helper()

	h := &harness{t: t, now: time.Unix(testNow, 0), procs: nil, argvs: nil, events: nil, scaler: nil}
	workers := Workers{Command: []string{"php", "artisan"}, Connection: testConnection(DriverRedis), EnvName: ""}
	h.scaler = NewScaler(group, workers, Deps{Start: h.start, Now: func() time.Time { return h.now }, Emit: h.emit})

	t.Cleanup(func() {
		for _, proc := range h.procs {
			proc.exit(0)
		}
	})

	return h
}

func (h *harness) start(argv []string) (Process, error) {
	proc := &fakeProc{pid: len(h.procs) + 1, done: make(chan struct{}), code: 0, signals: nil, stopped: false, finished: false}
	h.procs = append(h.procs, proc)
	h.argvs = append(h.argvs, argv)

	return proc, nil
}

func (h *harness) emit(event Event) { h.events = append(h.events, event) }

func (h *harness) observe(pending, reserved int64) {
	h.t.Helper()

	depths := []Depth{{Queue: testQueue, Pending: pending, Reserved: reserved, Delayed: 0, NextDue: time.Time{}}}

	err := h.scaler.Observe(Reading{Depths: depths, Err: nil})
	if err != nil {
		h.t.Fatalf("Observe: %v", err)
	}
}

func (h *harness) observeError() {
	h.t.Helper()

	err := h.scaler.Observe(Reading{Depths: nil, Err: errProbeDown})
	if err != nil {
		h.t.Fatalf("Observe: %v", err)
	}
}

func (h *harness) advance(d time.Duration) { h.now = h.now.Add(d) }

// signalled lists the pid of every signal sent, in pid order.
func (h *harness) signalled() []int {
	var pids []int

	for _, proc := range h.procs {
		for range proc.signals {
			pids = append(pids, proc.pid)
		}
	}

	return pids
}

func (h *harness) requireStarted(want int) {
	h.t.Helper()

	if got := len(h.procs); got != want {
		h.t.Fatalf("started %d workers, want %d", got, want)
	}
}

func (h *harness) requireSignalled(want ...int) {
	h.t.Helper()

	if got := h.signalled(); !slices.Equal(got, want) {
		h.t.Fatalf("signalled pids %v, want %v", got, want)
	}
}

func (h *harness) kinds() []EventKind {
	kinds := make([]EventKind, len(h.events))
	for i, event := range h.events {
		kinds[i] = event.Kind
	}

	return kinds
}

func maxThree(g *devconfig.Group) { g.Max = 3 }

func TestScalerScalesUpAtOnce(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))

	h.observe(0, 0)
	h.requireStarted(0)

	h.observe(25, 0)
	h.requireStarted(3)

	h.observe(25, 0)
	h.requireStarted(3)

	if !slices.Contains(h.argvs[0], "--queue="+testQueue) {
		t.Fatalf("worker argv %q has no --queue=%s", h.argvs[0], testQueue)
	}
}

func TestScalerScalesDownAfterCooldownOnePerPoll(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)

	h.observe(0, 0)
	h.observe(0, 0)
	h.requireSignalled()

	h.observe(0, 0)
	h.requireSignalled(3)

	h.observe(0, 0)
	h.requireSignalled(2, 3)

	h.observe(0, 0)
	h.requireSignalled(1, 2, 3)

	h.observe(0, 0)
	h.requireSignalled(1, 2, 3)

	for _, proc := range h.procs {
		proc.exit(sigtermExit)
	}

	h.observe(0, 0)
	h.requireStarted(3)

	if status := h.events[len(h.events)-1].Status; status == nil || status.Workers != 0 {
		t.Fatalf("last event %+v, want a status of 0 workers", h.events[len(h.events)-1])
	}
}

func TestScalerCooldownRestartsWhenTheBacklogReturns(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)

	h.observe(0, 0)
	h.observe(0, 0)
	h.observe(25, 0)
	h.observe(0, 0)
	h.observe(0, 0)
	h.requireSignalled()
}

func TestScalerKeepsWorkersWithJobsInFlight(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)

	for range 10 {
		h.observe(0, 3)
	}

	h.requireSignalled()
}

func TestScalerDoesNotReplaceOrResignalDrainingWorkers(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)

	for range 3 {
		h.observe(0, 0)
	}

	h.requireSignalled(3)

	h.observe(25, 0)
	h.requireStarted(3)

	err := h.scaler.DrainAll()
	if err != nil {
		t.Fatalf("DrainAll: %v", err)
	}

	h.requireSignalled(1, 2, 3)

	h.observe(25, 0)
	h.requireStarted(3)

	h.procs[0].exit(sigtermExit)
	h.observe(25, 0)
	h.requireStarted(4)
	h.requireSignalled(1, 2, 3)
}

func TestScalerPausesAfterThreeCrashes(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis)))
	h.observe(5, 0)

	for crash := range crashLimit {
		h.advance(time.Second)
		h.procs[crash].exit(1)
		h.observe(5, 0)
	}

	h.requireStarted(crashLimit)

	if !slices.Contains(h.kinds(), EventPaused) {
		t.Fatalf("events %v, want a pause", h.kinds())
	}

	h.advance(crashPause - time.Second)
	h.observe(5, 0)
	h.requireStarted(crashLimit)

	h.advance(time.Second)
	h.observe(5, 0)
	h.requireStarted(crashLimit + 1)
}

func TestScalerLateExitIsNotACrash(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis)))
	h.observe(5, 0)

	for exit := range crashLimit + 1 {
		h.advance(crashWindow)
		h.procs[exit].exit(0)
		h.observe(5, 0)
	}

	h.requireStarted(crashLimit + 2)

	if slices.Contains(h.kinds(), EventPaused) {
		t.Fatalf("events %v, want no pause", h.kinds())
	}
}

func TestScalerProbeErrorChangesNothing(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observeError()
	h.requireStarted(0)

	if len(h.events) != 0 {
		t.Fatalf("events %v before any reading, want none", h.kinds())
	}

	h.observe(25, 0)
	h.observe(0, 0)
	h.observe(0, 0)
	events := len(h.events)

	for range 10 {
		h.observeError()
	}

	h.requireStarted(3)
	h.requireSignalled()

	if len(h.events) != events {
		t.Fatalf("probe errors emitted %v", h.kinds()[events:])
	}

	h.observe(0, 0)
	h.requireSignalled(3)
}

func TestScalerReportsStatusOnlyOnChange(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)
	h.observe(25, 0)
	h.observe(25, 0)

	want := []EventKind{EventWorkerStarted, EventWorkerStarted, EventWorkerStarted, EventStatus}
	if !slices.Equal(h.kinds(), want) {
		t.Fatalf("events %v, want %v", h.kinds(), want)
	}

	got := h.events[len(h.events)-1].String()
	if want := "queue default: 3 workers, 25 pending, 0 running, 0 delayed"; got != want {
		t.Fatalf("status line %q, want %q", got, want)
	}
}

func TestScalerShutdownDoesNotResignalDrainingWorkers(t *testing.T) {
	t.Parallel()

	h := newHarness(t, newTestGroup(t, testConnection(DriverRedis), maxThree))
	h.observe(25, 0)

	for range 3 {
		h.observe(0, 0)
	}

	h.procs[2].exit(sigtermExit)

	err := h.scaler.Shutdown(time.Minute)
	if err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	h.requireSignalled(3)

	if !h.procs[0].stopped || !h.procs[1].stopped || h.procs[2].stopped {
		t.Fatalf("stopped %v %v %v, want the running workers stopped and the draining one left alone",
			h.procs[0].stopped, h.procs[1].stopped, h.procs[2].stopped)
	}

	exited := 0

	for _, event := range h.events {
		if event.Kind == EventWorkerExited {
			exited++
		}
	}

	if exited != 3 {
		t.Fatalf("%d worker_exited events, want 3", exited)
	}
}

func TestStatusLine(t *testing.T) {
	t.Parallel()

	event := Event{
		Status: &Status{Workers: 2, Draining: 1, Pending: 37, Running: 2, Delayed: 5},
		Exit:   nil,
		At:     time.Unix(testNow, 0),
		Kind:   EventStatus,
		Group:  testGroupName,
		PID:    0,
		Delay:  0,
	}

	if got, want := event.String(), "queue default: 2 workers (1 draining), 37 pending, 2 running, 5 delayed"; got != want {
		t.Fatalf("status line %q, want %q", got, want)
	}
}
