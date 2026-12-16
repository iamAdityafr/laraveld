//go:build unix

package supervise

import (
	"bytes"
	"sync"
)

const maxLineBytes = 4096

type ring struct {
	mu      sync.Mutex
	lines   []string
	next    int
	full    bool
	partial []byte
}

func newRing(capacity int) *ring {
	return &ring{
		mu:      sync.Mutex{},
		lines:   make([]string, capacity),
		next:    0,
		full:    false,
		partial: make([]byte, 0, maxLineBytes),
	}
}

func (r *ring) Write(data []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	rest := data
	for {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		r.appendPartial(line)

		if !found {
			return len(data), nil
		}

		r.push(lineOf(r.partial))
		r.partial = r.partial[:0]
		rest = after
	}
}

func (r *ring) Lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]string, 0, len(r.lines)+1)
	if r.full {
		out = append(out, r.lines[r.next:]...)
	}

	out = append(out, r.lines[:r.next]...)

	if len(r.partial) > 0 {
		out = append(out, lineOf(r.partial))
	}

	if len(out) > len(r.lines) {
		out = out[len(out)-len(r.lines):]
	}

	return out
}

func (r *ring) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()

	clear(r.lines)
	r.next = 0
	r.full = false
	r.partial = r.partial[:0]
}

func (r *ring) appendPartial(b []byte) {
	room := maxLineBytes - len(r.partial)
	r.partial = append(r.partial, b[:min(len(b), room)]...)
}

func (r *ring) push(line string) {
	r.lines[r.next] = line
	r.next = (r.next + 1) % len(r.lines)
	r.full = r.full || r.next == 0
}

func lineOf(b []byte) string {
	return string(bytes.TrimSuffix(b, []byte{'\r'}))
}
