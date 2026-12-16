//go:build unix

package supervise

import (
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, r *ring, chunks ...string) {
	t.Helper()

	for _, chunk := range chunks {
		n, err := r.Write([]byte(chunk))
		if err != nil || n != len(chunk) {
			t.Fatalf("write %q: n=%d err=%v", chunk, n, err)
		}
	}
}

func requireLines(t *testing.T, r *ring, want ...string) {
	t.Helper()

	if got := r.Lines(); !slices.Equal(got, want) {
		t.Fatalf("lines %q, want %q", got, want)
	}
}

func TestRingKeepsTheLastLines(t *testing.T) {
	t.Parallel()

	lines := newRing(3)
	write(t, lines, "one\ntwo\n", "three\nfour\nfive\n")

	requireLines(t, lines, "three", "four", "five")
}

func TestRingJoinsLinesSplitAcrossWrites(t *testing.T) {
	t.Parallel()

	lines := newRing(3)
	write(t, lines, "fir", "st\r\nsec", "ond")

	requireLines(t, lines, "first", "second")
}

func TestRingCountsAnUnfinishedLineAgainstCapacity(t *testing.T) {
	t.Parallel()

	lines := newRing(2)
	write(t, lines, "one\ntwo\nthree")

	requireLines(t, lines, "two", "three")
}

func TestRingTruncatesLongLines(t *testing.T) {
	t.Parallel()

	lines := newRing(2)
	long := strings.Repeat("x", maxLineBytes+10)
	write(t, lines, long[:maxLineBytes-1], long[maxLineBytes-1:]+"\nnext\n")

	requireLines(t, lines, long[:maxLineBytes], "next")
}

func TestRingResetForgetsEverything(t *testing.T) {
	t.Parallel()

	lines := newRing(2)
	write(t, lines, "one\ntwo\nthree\npartial")
	lines.Reset()

	requireLines(t, lines)

	write(t, lines, "after\n")
	requireLines(t, lines, "after")
}
