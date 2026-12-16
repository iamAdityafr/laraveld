package stack

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/watch"
)

const runTimeout = 5 * time.Second

type recorder struct {
	mu     sync.Mutex
	events []Event
	seen   chan Event
}

func newRecorder() *recorder {
	return &recorder{mu: sync.Mutex{}, events: nil, seen: make(chan Event, 16)}
}

func (r *recorder) report(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
	r.seen <- e
}

func (r *recorder) next(t *testing.T) Event {
	t.Helper()

	select {
	case e := <-r.seen:
		return e
	case <-time.After(runTimeout):
		t.Fatal("no event within the timeout")

		return Event{}
	}
}

func unit(name string, watching bool, run Runner) Unit {
	part := Part{Name: name, Kind: Process, Watch: watching, Group: "", Process: devconfig.Process{}}

	return Unit{Parts: []Part{part}, Run: run}
}

func TestRunRetriesAPartThatWentDownOnTheNextChangeOnly(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	changes := make(chan watch.Batch)
	runs := make(chan string, 16)
	failure := errors.New("crashed")

	flaky := unit("flaky", true, func(ctx context.Context, _ Feed) error {
		runs <- "flaky"

		return failure
	})
	steady := unit("steady", true, func(ctx context.Context, feed Feed) error {
		runs <- "steady"
		<-ctx.Done()

		return nil
	})
	silent := unit("silent", false, func(ctx context.Context, feed Feed) error {
		if feed.Changes != nil {
			t.Error("a part that does not watch got changes")
		}

		<-ctx.Done()

		return nil
	})

	events := newRecorder()
	done := make(chan error, 1)

	go func() { done <- Run(ctx, []Unit{flaky, steady, silent}, changes, nil, events.report) }()

	if down := events.next(t); down.Kind != Down || down.Name != "flaky" || down.Error != failure.Error() {
		t.Fatalf("event %+v, want flaky down", down)
	}

	changes <- watch.Batch{Paths: []string{"app/A.php"}, At: time.Time{}, Err: nil}

	if down := events.next(t); down.Name != "flaky" {
		t.Fatalf("event %+v, want flaky down again after its retry", down)
	}

	cancel()
	close(changes)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(runTimeout):
		t.Fatal("Run did not return after cancel")
	}

	close(runs)

	counts := map[string]int{}
	for name := range runs {
		counts[name]++
	}

	if counts["flaky"] != 2 || counts["steady"] != 1 {
		t.Fatalf("runs %v, want flaky twice and steady once", counts)
	}
}

func TestBundleRunsEveryQueuePartAsOneUnit(t *testing.T) {
	t.Parallel()

	part := func(name string, kind Kind) Part {
		return Part{Name: name, Kind: kind, Watch: true, Group: "", Process: devconfig.Process{}}
	}

	parts := []Part{
		part(ServeName, Serve), part(QueuePartName("a"), Queue), part(WSName, WS), part(QueuePartName("b"), Queue),
	}

	got := Bundle(parts)

	want := [][]string{{ServeName}, {QueuePartName("a"), QueuePartName("b")}, {WSName}}
	if len(got) != len(want) {
		t.Fatalf("Bundle = %v, want %v", got, want)
	}

	for i, bundle := range got {
		if !slices.Equal(Names(bundle), want[i]) {
			t.Fatalf("bundle %d = %v, want %v", i, Names(bundle), want[i])
		}
	}
}

func TestRunReportsEveryPartOfAUnitThatWentDown(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	failure := errors.New("crashed")
	both := unit("first", false, func(context.Context, Feed) error { return failure })
	both.Parts = append(both.Parts, unit("second", false, nil).Parts...)

	events := newRecorder()
	done := make(chan error, 1)

	go func() { done <- Run(ctx, []Unit{both}, nil, nil, events.report) }()

	for _, name := range []string{"first", "second"} {
		if down := events.next(t); down.Kind != Down || down.Name != name || down.Error != failure.Error() {
			t.Fatalf("event %+v, want %s down", down, name)
		}
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("Run = %v, want nil once the stack stops", err)
	}
}

func TestRunRoutesRestartsToTheRunningUnitAndRerunsADownOne(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	asked := make(chan string, 1)
	runs := make(chan string, 4)

	steady := unit("steady", false, func(ctx context.Context, feed Feed) error {
		runs <- "steady"

		for {
			select {
			case <-ctx.Done():
				return nil
			case restart := <-feed.Restarts:
				asked <- restart.Name

				close(restart.Done)
			}
		}
	})
	flaky := unit("flaky", false, func(context.Context, Feed) error {
		runs <- "flaky"

		return errors.New("crashed")
	})

	restarts := make(chan Restart)
	events := newRecorder()
	done := make(chan error, 1)

	go func() { done <- Run(ctx, []Unit{steady, flaky}, nil, restarts, events.report) }()

	if down := events.next(t); down.Name != "flaky" {
		t.Fatalf("event %+v, want flaky down", down)
	}

	for _, name := range []string{"steady", "flaky", "nope"} {
		answered := make(chan struct{})
		restarts <- Restart{Name: name, Done: answered}

		select {
		case <-answered:
		case <-time.After(runTimeout):
			t.Fatalf("restart of %s not answered", name)
		}
	}

	if name := <-asked; name != "steady" {
		t.Fatalf("running unit asked to restart %s, want steady", name)
	}

	if down := events.next(t); down.Name != "flaky" {
		t.Fatalf("event %+v, want flaky down again after its restart", down)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}

	close(runs)

	counts := map[string]int{}
	for name := range runs {
		counts[name]++
	}

	if counts["flaky"] != 2 || counts["steady"] != 1 {
		t.Fatalf("runs %v, want flaky twice and steady once", counts)
	}
}
