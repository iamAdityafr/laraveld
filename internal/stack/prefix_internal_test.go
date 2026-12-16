package stack

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
)

func uncolored(_, text string) string { return text }

func TestLinesPadsNamesAndFlushesThePartialLineOnClose(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	console := NewConsole([]string{ServeName, QueuePartName(devconfig.DefaultGroupName)}, uncolored)
	serve := console.Lines(&out, ServeName)

	for _, chunk := range []string{"INFO  Server ", "running\nsecond", " line\nunfinished"} {
		_, err := serve.Write([]byte(chunk))
		if err != nil {
			t.Fatal(err)
		}
	}

	err := serve.Close()
	if err != nil {
		t.Fatal(err)
	}

	want := "serve         | INFO  Server running\n" +
		"serve         | second line\n" +
		"serve         | unfinished\n"
	if out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}

func TestLinesColourThePrefixOnly(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	paint := func(sgr, text string) string { return "<" + sgr + ">" + text + "</>" }
	console := NewConsole([]string{"a", "bb"}, paint)

	for _, name := range []string{"a", "bb"} {
		_, err := fmt.Fprintln(console.Lines(&out, name), "x")
		if err != nil {
			t.Fatal(err)
		}
	}

	want := "<" + palette[0] + ">a  | </>x\n<" + palette[1] + ">bb | </>x\n"
	if out.String() != want {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
}

type writeLog struct {
	writes []string
}

func (w *writeLog) Write(data []byte) (int, error) {
	w.writes = append(w.writes, string(data))

	return len(data), nil
}

func TestConcurrentWritersNeverInterleaveWithinALine(t *testing.T) {
	t.Parallel()

	const (
		writers = 8
		lines   = 200
	)

	var log writeLog

	names := make([]string, writers)
	for i := range names {
		names[i] = fmt.Sprintf("part%d", i)
	}

	console := NewConsole(names, uncolored)

	var writing sync.WaitGroup

	for _, name := range names {
		writer := console.Lines(&log, name)

		writing.Go(func() {
			for i := range lines {
				for _, chunk := range []string{name + " line ", strconv.Itoa(i), " end\n"} {
					_, _ = writer.Write([]byte(chunk))
				}
			}
		})
	}

	writing.Wait()

	if len(log.writes) != writers*lines {
		t.Fatalf("%d writes, want one per line: %d", len(log.writes), writers*lines)
	}

	for _, write := range log.writes {
		name, line, found := strings.Cut(write, " | ")
		if !found || !strings.HasPrefix(line, name+" line ") || !strings.HasSuffix(line, " end\n") {
			t.Fatalf("write %q is not one whole line of its part", write)
		}
	}
}
