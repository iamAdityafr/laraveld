// Package clock is time as an effect that code waiting on it takes as a
// dependency: the current time and one-shot timers, so tests drive time by
// hand, and the backoff that retries after a failure wait by.
package clock

import (
	"math/bits"
	"time"
)

const (
	firstBackoff = time.Second
	maxBackoff   = 30 * time.Second
)

// Clock tells the time and starts timers.
type Clock interface {
	Now() time.Time
	// Timer fires once, d from now; stop stops it and reports whether it
	// had not fired yet.
	Timer(d time.Duration) (fire <-chan time.Time, stop func() bool)
}

// System is Clock on the wall clock.
type System struct{}

// Now is the current wall-clock time.
func (System) Now() time.Time { return time.Now() }

// Timer starts a wall-clock timer.
func (System) Timer(d time.Duration) (<-chan time.Time, func() bool) {
	timer := time.NewTimer(d)

	return timer.C, timer.Stop
}

// Backoff is how long the attempt-th failure in a row waits before the next
// try: one second, doubling up to thirty.
func Backoff(attempt int) time.Duration {
	shift := min(max(attempt-1, 0), bits.Len64(uint64(maxBackoff/firstBackoff)))

	return min(firstBackoff<<shift, maxBackoff)
}
