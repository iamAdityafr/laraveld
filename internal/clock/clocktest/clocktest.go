// Package clocktest is a clock.Clock whose time moves only when a test
// advances it.
package clocktest

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/testwait"
)

// Timer is a timer started on a Fake.
type Timer struct {
	// Delay is the duration the timer was started with.
	Delay time.Duration

	clock *Fake
	at    time.Time
	fire  chan time.Time
}

// Fake is a clock.Clock that starts at a fixed time. Its timers fire when
// Advance reaches them or when a test fires them; every timer started is
// also handed out in order by Next. It is safe for concurrent use.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	pending []*Timer
	started []*Timer
	taken   int
}

// New returns a Fake whose time is now.
func New(now time.Time) *Fake {
	return &Fake{mu: sync.Mutex{}, now: now, pending: nil, started: nil, taken: 0}
}

// Now is the fake's current time.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.now
}

// Timer starts a timer delay from the fake's now; one of no more than zero
// fires at once.
func (f *Fake) Timer(delay time.Duration) (<-chan time.Time, func() bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	timer := &Timer{Delay: delay, clock: f, at: f.now.Add(delay), fire: make(chan time.Time, 1)}
	f.started = append(f.started, timer)

	if delay <= 0 {
		timer.fire <- f.now

		return timer.fire, func() bool { return false }
	}

	f.pending = append(f.pending, timer)

	return timer.fire, func() bool { return f.stop(timer) }
}

// Advance moves the fake's time on by d and fires every timer due by then.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.now = f.now.Add(d)
	f.pending = slices.DeleteFunc(f.pending, func(timer *Timer) bool {
		if timer.at.After(f.now) {
			return false
		}

		timer.fire <- f.now

		return true
	})
}

// Next waits for the next timer started after the ones Next returned
// before, and fails the test unless it was started with want.
func (f *Fake) Next(tb testing.TB, want time.Duration) *Timer {
	tb.Helper()

	var timer *Timer

	testwait.Untilf(tb, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()

		if f.taken == len(f.started) {
			return false
		}

		timer = f.started[f.taken]
		f.taken++

		return true
	}, "a timer of %v starts", want)

	if timer.Delay != want {
		tb.Fatalf("timer of %v, want %v", timer.Delay, want)
	}

	return timer
}

// NoNext fails the test when a timer was started that Next has not returned.
func (f *Fake) NoNext(tb testing.TB) {
	tb.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.taken < len(f.started) {
		tb.Fatalf("unexpected timer of %v", f.started[f.taken].Delay)
	}
}

// AwaitEarliest waits until the earliest pending timer is due at want.
func (f *Fake) AwaitEarliest(tb testing.TB, want time.Time) {
	tb.Helper()

	testwait.Untilf(tb, func() bool {
		at, armed := f.earliest()

		return armed && at.Equal(want)
	}, "the earliest timer is due at %v", want)
}

// Fire moves the fake's time on to when the timer is due, firing it and
// every other timer due by then.
func (t *Timer) Fire() {
	t.clock.Advance(max(t.at.Sub(t.clock.Now()), 0))
}

func (f *Fake) stop(timer *Timer) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	i := slices.Index(f.pending, timer)
	if i < 0 {
		return false
	}

	f.pending = slices.Delete(f.pending, i, i+1)

	return true
}

func (f *Fake) earliest() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.pending) == 0 {
		return time.Time{}, false
	}

	return slices.MinFunc(f.pending, func(a, b *Timer) int { return a.at.Compare(b.at) }).at, true
}
