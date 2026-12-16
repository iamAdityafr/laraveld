package stack

import (
	"context"
	"errors"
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

	return Unit{Part: part, Run: run}
}

func TestRunRetriesAPartThatWentDownOnTheNextChangeOnly(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	changes := make(chan watch.Batch)
	runs := make(chan string, 16)
	failure := errors.New("crashed")

	flaky := unit("flaky", true, func(ctx context.Context, _ <-chan watch.Batch) error {
		runs <- "flaky"

		return failure
	})
	steady := unit("steady", true, func(ctx context.Context, changes <-chan watch.Batch) error {
		runs <- "steady"
		<-ctx.Done()

		return nil
	})
	silent := unit("silent", false, func(ctx context.Context, changes <-chan watch.Batch) error {
		if changes != nil {
			t.Error("a part that does not watch got changes")
		}

		<-ctx.Done()

		return nil
	})

	events := newRecorder()
	done := make(chan error, 1)

	go func() { done <- Run(ctx, []Unit{flaky, steady, silent}, changes, events.report) }()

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
