package watch

import (
	"errors"
	"slices"
	"testing"
	"time"
)

const fanoutTimeout = 5 * time.Second

func receiveBatch(t *testing.T, ch <-chan Batch) (Batch, bool) {
	t.Helper()

	select {
	case b, ok := <-ch:
		return b, ok
	case <-time.After(fanoutTimeout):
		t.Fatal("no batch within the timeout")

		return Batch{}, false
	}
}

func TestFanoutMergesForABusyConsumerOnly(t *testing.T) {
	t.Parallel()

	in := make(chan Batch)
	outs := Fanout(in, 2)
	busy, ready := outs[0], outs[1]

	for _, path := range []string{"b.php", "a.php"} {
		in <- Batch{Paths: []string{path}, At: time.Time{}, Err: nil}

		got, _ := receiveBatch(t, ready)
		if !slices.Equal(got.Paths, []string{path}) {
			t.Fatalf("the ready consumer got %q, want %q", got.Paths, path)
		}
	}

	got, _ := receiveBatch(t, busy)
	if !slices.Equal(got.Paths, []string{"a.php", "b.php"}) {
		t.Fatalf("the busy consumer got %q, want both paths merged", got.Paths)
	}
}

func TestFanoutPassesTheErrorAndClosesEveryConsumer(t *testing.T) {
	t.Parallel()

	failure := errors.New("watch failed")
	in := make(chan Batch, 1)
	outs := Fanout(in, 3)

	in <- Batch{Paths: nil, At: time.Time{}, Err: failure}
	close(in)

	for i, out := range outs {
		got, ok := receiveBatch(t, out)
		if !ok || !errors.Is(got.Err, failure) {
			t.Fatalf("consumer %d got %+v (open %v), want the error", i, got, ok)
		}

		if _, ok := receiveBatch(t, out); ok {
			t.Fatalf("consumer %d is still open", i)
		}
	}
}
