package stack

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
)

const (
	prefixSeparator = " | "
	maxLineBytes    = 64 << 10
)

// Prefixed is line as the output of the part called name, unpadded.
func Prefixed(name, line string) string { return name + prefixSeparator + line }

//nolint:gochecknoglobals // the fixed palette parts are coloured from, in order
var palette = []string{"36", "33", "32", "35", "34", "96", "93", "92", "95", "94"}

// Console writes the output of the stack's parts to shared streams: whole
// lines, one write per line under one lock, each prefixed with its part's
// name padded to the longest name.
type Console struct {
	mu    sync.Mutex
	names []string
	width int
	paint func(sgr, text string) string
}

// NewConsole returns the console of the parts named names. paint renders a
// prefix in a colour given as an SGR parameter; one that ignores it leaves
// the output uncoloured. Each name gets a colour by its position in names.
func NewConsole(names []string, paint func(sgr, text string) string) *Console {
	width := 0
	for _, name := range names {
		width = max(width, len(name))
	}

	return &Console{mu: sync.Mutex{}, names: names, width: width, paint: paint}
}

// Lines returns the writer of name's lines to dst. Its Close writes a last
// line left without a newline.
func (c *Console) Lines(dst io.Writer, name string) *Lines {
	padded := name + strings.Repeat(" ", max(0, c.width-len(name))) + prefixSeparator

	prefix := padded
	if i := slices.Index(c.names, name); i >= 0 {
		prefix = c.paint(palette[i%len(palette)], padded)
	}

	return &Lines{console: c, dst: dst, prefix: []byte(prefix), partial: nil, line: nil}
}

// Whole returns a writer that writes each write to dst as it is, under the
// console's lock, for output that is already whole lines.
func (c *Console) Whole(dst io.Writer) io.Writer {
	return &whole{console: c, dst: dst}
}

// Lines is the line-prefixing writer of one part's stream.
type Lines struct {
	console *Console
	dst     io.Writer
	prefix  []byte
	partial []byte
	line    []byte
}

// Write writes every complete line of data with the prefix, and keeps an
// unfinished last line until the next write completes it or it grows past
// 64 KiB.
func (l *Lines) Write(data []byte) (int, error) {
	l.console.mu.Lock()
	defer l.console.mu.Unlock()

	rest := data
	for {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		l.partial = append(l.partial, line...)

		if !found && len(l.partial) < maxLineBytes {
			return len(data), nil
		}

		err := l.flush()
		if err != nil {
			return 0, err
		}

		if !found {
			return len(data), nil
		}

		rest = after
	}
}

// Close writes a last line left without a newline.
func (l *Lines) Close() error {
	l.console.mu.Lock()
	defer l.console.mu.Unlock()

	if len(l.partial) == 0 {
		return nil
	}

	return l.flush()
}

func (l *Lines) flush() error {
	l.line = append(append(append(l.line[:0], l.prefix...), l.partial...), '\n')
	l.partial = l.partial[:0]

	_, err := l.dst.Write(l.line)
	if err != nil {
		return fmt.Errorf("write a line of output: %w", err)
	}

	return nil
}

type whole struct {
	console *Console
	dst     io.Writer
}

func (w *whole) Write(data []byte) (int, error) {
	w.console.mu.Lock()
	defer w.console.mu.Unlock()

	n, err := w.dst.Write(data)
	if err != nil {
		return n, fmt.Errorf("write output: %w", err)
	}

	return n, nil
}
