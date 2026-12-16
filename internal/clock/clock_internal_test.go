package clock

import (
	"testing"
	"time"
)

func TestBackoffDoublesUpToTheCap(t *testing.T) {
	t.Parallel()

	want := []time.Duration{
		time.Second, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		maxBackoff, maxBackoff,
	}

	for attempt, delay := range want {
		if got := Backoff(attempt); got != delay {
			t.Errorf("Backoff(%d) = %v, want %v", attempt, got, delay)
		}
	}

	if got := Backoff(1 << 20); got != maxBackoff {
		t.Errorf("Backoff(1<<20) = %v, want %v", got, maxBackoff)
	}
}
