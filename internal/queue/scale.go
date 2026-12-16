//go:build unix

package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/supervise"
)

const (
	// crashWindow is how soon after its start an exit counts as a crash.
	crashWindow = 15 * time.Second
	// crashLimit is how many crashes in a row pause a group.
	crashLimit = 3
	// crashPause is how long a paused group starts no worker.
	crashPause = 30 * time.Second
)

var (
	errInvalidGroup = errors.New("invalid queue group")
	errOutOfRange   = errors.New("out of range")
	errQueueName    = errors.New("must be non-empty and free of commas")
)

// Group is one autoscaled set of workers sharing a list of queues, with every
// setting checked and in the unit queue:work takes.
type Group struct {
	name          string
	queues        []string
	min           int
	max           int
	jobsPerWorker int
	poll          time.Duration
	cooldown      int
	memory        int
	timeout       Seconds
	tries         int
	sleep         Seconds
	maxTime       Seconds
}

// NewGroup checks cfg and resolves its defaults against conn: the
// connection's own queue when cfg names none, and the driver's --max-time
// when cfg sets none.
func NewGroup(name string, cfg devconfig.Group, conn Connection) (Group, error) {
	group := Group{
		name:          name,
		queues:        cfg.Queues,
		min:           cfg.Min,
		max:           cfg.Max,
		jobsPerWorker: cfg.JobsPerWorker,
		poll:          time.Duration(cfg.Poll),
		cooldown:      cfg.Cooldown,
		memory:        cfg.Memory,
		timeout:       0,
		tries:         cfg.Tries,
		sleep:         0,
		maxTime:       conn.spec.defaultMaxTime,
	}

	if len(group.queues) == 0 {
		group.queues = []string{conn.queue}
	}

	var errs []error

	seconds := func(key string, d devconfig.Duration) Seconds {
		s, err := wholeSeconds(time.Duration(d))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %w", key, err))
		}

		return s
	}

	group.timeout = seconds("timeout", cfg.Timeout)
	group.sleep = seconds("sleep", cfg.Sleep)

	if cfg.MaxTime != nil {
		group.maxTime = seconds("max_time", *cfg.MaxTime)
	}

	errs = append(errs, group.check()...)

	err := errors.Join(errs...)
	if err != nil {
		return Group{}, fmt.Errorf("%w %q: %w", errInvalidGroup, name, err)
	}

	return group, nil
}

func (g Group) check() []error {
	var errs []error

	for _, queue := range g.queues {
		if queue == "" || strings.Contains(queue, queueSeparator) {
			errs = append(errs, fmt.Errorf("queue name %q: %w", queue, errQueueName))
		}
	}

	outOfRange := func(key string, value any, want string) {
		errs = append(errs, fmt.Errorf("%s %v: %w, want %s", key, value, errOutOfRange, want))
	}

	if g.max < 1 {
		outOfRange("max", g.max, "at least 1")
	}

	if g.min < 0 || g.min > g.max {
		outOfRange("min", g.min, "0 to max")
	}

	if g.jobsPerWorker < 1 {
		outOfRange("jobs_per_worker", g.jobsPerWorker, "at least 1")
	}

	if g.poll <= 0 {
		outOfRange("poll", g.poll, "more than 0s")
	}

	if g.cooldown < 1 {
		outOfRange("cooldown", g.cooldown, "at least 1")
	}

	if g.memory < 1 {
		outOfRange("memory", g.memory, "at least 1")
	}

	if g.tries < 0 {
		outOfRange("tries", g.tries, "0 (unlimited) or more")
	}

	return errs
}

// Name is the group's name.
func (g Group) Name() string { return g.name }

// Queues is the group's queues, in priority order.
func (g Group) Queues() []string { return g.queues }

// Poll is how often the group wants its backlog read.
func (g Group) Poll() time.Duration { return g.poll }

// Totals is a group's backlog summed over its queues.
type Totals struct {
	Pending  int64
	Reserved int64
	Delayed  int64
}

// TotalsOf sums depths.
func TotalsOf(depths []Depth) Totals {
	var totals Totals

	for _, depth := range depths {
		totals.Pending += depth.Pending
		totals.Reserved += depth.Reserved
		totals.Delayed += depth.Delayed
	}

	return totals
}

// Target is how many workers g should have for backlog d while live workers
// run: one per jobs_per_worker pending jobs, never fewer than the jobs in
// flight that live workers hold, clamped to [min, max]. Jobs in flight alone
// never add a worker: a job reserved by a dead worker stays reserved until
// retry_after, and a new worker could not take it.
func Target(d Totals, live int, g Group) int {
	perWorker := int64(g.jobsPerWorker)
	want := min(d.Pending/perWorker, int64(g.max))

	if d.Pending%perWorker != 0 {
		want++
	}

	want = max(want, min(d.Reserved, int64(live)))

	return min(max(int(want), g.min), g.max)
}

// Process is a started worker; *procgroup.Group is one.
type Process interface {
	PID() int
	Done() <-chan struct{}
	ExitCode() int
	Err() error
	Signal(sig syscall.Signal) error
	Stop(ctx context.Context, grace time.Duration) error
}

// Deps are a Scaler's effects.
type Deps struct {
	// Start starts a worker with argv.
	Start func(argv []string) (Process, error)
	// Now is the current time.
	Now func() time.Time
	// Emit reports an event.
	Emit func(Event)
}

// Reading is one read of a group's backlog: the depths of its queues in the
// group's order, or why they could not be read.
type Reading struct {
	Depths []Depth
	Err    error
}

type worker struct {
	proc     Process
	started  time.Time
	draining bool
}

// Scaler owns one group's workers: it starts and drains them as the backlog
// changes. It is not safe for concurrent use; Run drives it from one
// goroutine.
type Scaler struct {
	group   Group
	workers Workers
	deps    Deps
	// live holds every worker that has not exited, draining ones
	// included, oldest first.
	live        []*worker
	below       int
	crashes     int
	pausedUntil time.Time
	totals      Totals
	measured    bool
	reported    *Status
	exited      chan struct{}
}

// NewScaler returns the scaler of group, starting workers as workers says.
func NewScaler(group Group, workers Workers, deps Deps) *Scaler {
	return &Scaler{
		group:       group,
		workers:     workers,
		deps:        deps,
		live:        nil,
		below:       0,
		crashes:     0,
		pausedUntil: time.Time{},
		totals:      Totals{},
		measured:    false,
		reported:    nil,
		exited:      make(chan struct{}, 1),
	}
}

// Run applies every reading and drain request until ctx is done or starting
// or signalling a worker fails. It leaves the workers running; Shutdown stops
// them.
func (s *Scaler) Run(ctx context.Context, readings <-chan Reading, drains <-chan struct{}) error {
	for {
		var err error

		select {
		case <-ctx.Done():
			return nil
		case reading := <-readings:
			err = s.Observe(reading)
		case <-drains:
			err = s.DrainAll()
		case <-s.exited:
			s.reap()
			s.report()
		}

		if err != nil {
			return err
		}
	}
}

// Observe takes note of exited workers, then scales to a reading: up at once,
// down by one worker per reading once cooldown readings in a row wanted
// fewer. A reading that failed changes nothing.
func (s *Scaler) Observe(reading Reading) error {
	s.reap()
	defer s.report()

	if reading.Err != nil {
		return nil
	}

	s.totals, s.measured = TotalsOf(reading.Depths), true

	live := len(s.live)
	want := Target(s.totals, live, s.group)

	switch {
	case want > live:
		s.below = 0

		return s.startWorkers(want-live, reading.Depths)
	case want < live:
		s.below++
		if s.below >= s.group.cooldown {
			return s.drainNewest()
		}
	default:
		s.below = 0
	}

	return nil
}

// DrainAll asks every worker that is not draining yet to finish its current
// job and exit, as after a code change. Readings start fresh workers as
// needed.
func (s *Scaler) DrainAll() error {
	defer s.report()

	for _, w := range s.live {
		if w.draining {
			continue
		}

		err := s.drain(w)
		if err != nil {
			return err
		}
	}

	return nil
}

// Shutdown sends SIGTERM to every worker not draining yet, waits up to grace
// for all of them, then kills what is left.
func (s *Scaler) Shutdown(grace time.Duration) error {
	errs := make([]error, len(s.live))

	var wg sync.WaitGroup

	for i, w := range s.live {
		signalled := w.draining
		w.draining = true

		wg.Go(func() { errs[i] = stop(w.proc, signalled, grace) })
	}

	wg.Wait()
	s.reap()
	s.report()

	err := errors.Join(errs...)
	if err != nil {
		return fmt.Errorf("stop workers of queue group %q: %w", s.group.name, err)
	}

	return nil
}

func stop(proc Process, signalled bool, grace time.Duration) error {
	if !signalled {
		return proc.Stop(context.Background(), grace)
	}

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-proc.Done():
		return nil
	case <-timer.C:
	}

	err := proc.Signal(syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}

	<-proc.Done()

	return nil
}

func (s *Scaler) startWorkers(n int, depths []Depth) error {
	if s.deps.Now().Before(s.pausedUntil) {
		return nil
	}

	for range n {
		argv := s.workers.argv(s.group, depths)

		proc, err := s.deps.Start(argv)
		if err != nil {
			return fmt.Errorf("start a worker of queue group %q: %w", s.group.name, err)
		}

		started := s.deps.Now()
		s.live = append(s.live, &worker{proc: proc, started: started, draining: false})

		go s.notifyExit(proc)

		event := s.event(EventWorkerStarted, started)
		event.PID = proc.PID()
		s.deps.Emit(event)
	}

	return nil
}

func (s *Scaler) notifyExit(proc Process) {
	<-proc.Done()

	select {
	case s.exited <- struct{}{}:
	default:
	}
}

func (s *Scaler) drainNewest() error {
	for i := len(s.live) - 1; i >= 0; i-- {
		if !s.live[i].draining {
			return s.drain(s.live[i])
		}
	}

	return nil
}

func (s *Scaler) drain(w *worker) error {
	err := w.proc.Signal(syscall.SIGTERM)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("drain a worker of queue group %q: %w", s.group.name, err)
	}

	w.draining = true

	event := s.event(EventWorkerDraining, s.deps.Now())
	event.PID = w.proc.PID()
	s.deps.Emit(event)

	return nil
}

// reap drops the workers that have exited and counts crashes: exits of
// workers that were not draining, within crashWindow of their start.
func (s *Scaler) reap() {
	now := s.deps.Now()
	kept := s.live[:0]

	for _, w := range s.live {
		select {
		case <-w.proc.Done():
			s.exit(w, now)
		default:
			kept = append(kept, w)
		}
	}

	clear(s.live[len(kept):])
	s.live = kept
}

func (s *Scaler) exit(w *worker, now time.Time) {
	uptime := now.Sub(w.started)

	exited := s.event(EventWorkerExited, now)
	exited.PID = w.proc.PID()
	exited.Exit = &supervise.Exit{
		Code:   w.proc.ExitCode(),
		Uptime: supervise.Millis(uptime),
		Error:  errorText(w.proc.Err()),
	}
	s.deps.Emit(exited)

	switch {
	case w.draining:
		return
	case uptime >= crashWindow:
		s.crashes = 0

		return
	}

	s.crashes++
	if s.crashes < crashLimit {
		return
	}

	s.crashes = 0
	s.pausedUntil = now.Add(crashPause)
	paused := s.event(EventPaused, now)
	paused.Delay = supervise.Millis(crashPause)
	s.deps.Emit(paused)
}

func (s *Scaler) status() Status {
	draining := 0

	for _, w := range s.live {
		if w.draining {
			draining++
		}
	}

	return Status{
		Workers:  len(s.live),
		Draining: draining,
		Pending:  s.totals.Pending,
		Running:  s.totals.Reserved,
		Delayed:  s.totals.Delayed,
	}
}

// report emits the group's status when it differs from the last one
// emitted. Nothing is reported before the first successful reading.
func (s *Scaler) report() {
	if !s.measured {
		return
	}

	status := s.status()
	if s.reported != nil && *s.reported == status {
		return
	}

	s.reported = &status

	event := s.event(EventStatus, s.deps.Now())
	event.Status = &status
	s.deps.Emit(event)
}

func (s *Scaler) event(kind EventKind, at time.Time) Event {
	return Event{Status: nil, Exit: nil, At: at, Kind: kind, Group: s.group.name, PID: 0, Delay: 0}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
