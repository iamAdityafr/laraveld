package stack

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/stubbedev/laraveld/internal/watch"
)

// Runner runs a part until ctx ends. changes are the app's file changes, nil
// for a part that does not watch them.
type Runner func(ctx context.Context, changes <-chan watch.Batch) error

// Unit is a planned part and what runs it.
type Unit struct {
	Part

	Run Runner
}

// EventKind names a lifecycle event of the stack.
type EventKind string

// Down is emitted when a part's Runner returned while the stack runs: the
// part stays down until the next change batch.
const Down EventKind = "down"

// Event is one lifecycle event of the stack.
type Event struct {
	At    time.Time `json:"at"`
	Kind  EventKind `json:"event"`
	Name  string    `json:"name"`
	Error string    `json:"error,omitempty"`
}

// String renders e as a status line.
func (e Event) String() string {
	line := e.Name + ": " + string(e.Kind)
	if e.Error != "" {
		line += " error=" + e.Error
	}

	return line
}

// Run runs every unit at once until ctx ends, and returns once all have
// stopped. A unit whose Runner returns while ctx lasts is reported as Down
// and run again on the next batch of changes it watches; the others keep
// running. changes are the app's file changes, fanned out to the units that
// watch; it must be closed once ctx ends, and nil runs no unit watching.
// Run returns the errors of the units' last runs.
func Run(ctx context.Context, units []Unit, changes <-chan watch.Batch, report func(Event)) error {
	feeds := feedsOf(units, changes)
	errs := make([]error, len(units))

	var wg sync.WaitGroup

	for i, unit := range units {
		wg.Go(func() { errs[i] = keep(ctx, unit, feeds[i], report) })
	}

	wg.Wait()

	return errors.Join(errs...)
}

func feedsOf(units []Unit, changes <-chan watch.Batch) []<-chan watch.Batch {
	feeds := make([]<-chan watch.Batch, len(units))
	if changes == nil {
		return feeds
	}

	watching := 0

	for _, unit := range units {
		if unit.Watch {
			watching++
		}
	}

	fanned := watch.Fanout(changes, watching)

	for i, unit := range units {
		if unit.Watch {
			feeds[i], fanned = fanned[0], fanned[1:]
		}
	}

	return feeds
}

func keep(ctx context.Context, unit Unit, changes <-chan watch.Batch, report func(Event)) error {
	for {
		err := unit.Run(ctx, changes)
		if ctx.Err() != nil {
			return err
		}

		report(Event{At: time.Now().UTC(), Kind: Down, Name: unit.Name, Error: errorText(err)})

		if !nextChange(ctx, changes) {
			return nil
		}
	}
}

func nextChange(ctx context.Context, changes <-chan watch.Batch) bool {
	select {
	case <-ctx.Done():
		return false
	case batch, ok := <-changes:
		if ok && batch.Err == nil {
			return true
		}
	}

	<-ctx.Done()

	return false
}

func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
