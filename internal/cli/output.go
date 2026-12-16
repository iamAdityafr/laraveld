package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const statusPrefix = programName + ": "

type outputMode int

const (
	modePlain outputMode = iota
	modeStyled
	modeJSON
)

// Output writes what a command produces: its result on stdout; status lines,
// lifecycle events and errors on stderr, prefixed with the program name. With
// --json, results and events are JSON on stdout and errors JSON on stderr.
type Output struct {
	stdout io.Writer
	stderr io.Writer
	mode   outputMode
	quiet  bool
	paint  painter
}

// Result writes a command's result: v as one JSON document with --json,
// otherwise whatever text writes.
func (o Output) Result(v any, text func(io.Writer)) error {
	if o.mode == modeJSON {
		return writeJSON(o.stdout, v)
	}

	text(o.stdout)

	return nil
}

// Statusf writes one status line to stderr, unless --quiet.
func (o Output) Statusf(format string, args ...any) {
	if o.quiet {
		return
	}

	_, _ = fmt.Fprintf(o.stderr, statusPrefix+format+"\n", args...)
}

// Event reports one lifecycle event of a long-running command: a JSON line on
// stdout with --json, otherwise its String form as a status line.
func (o Output) Event(event fmt.Stringer) error {
	if o.mode == modeJSON {
		return writeJSON(o.stdout, event)
	}

	o.Statusf("%s", event)

	return nil
}

// ChildStdout is where a long-running command passes its children's stdout
// through: stdout, or stderr with --json, where stdout carries the events.
func (o Output) ChildStdout() io.Writer {
	if o.mode == modeJSON {
		return o.stderr
	}

	return o.stdout
}

// ChildStderr is where a long-running command passes its children's stderr
// through.
func (o Output) ChildStderr() io.Writer {
	return o.stderr
}

type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorDocument struct {
	Error errorBody `json:"error"`
}

func (o Output) report(err error, result outcome) {
	if o.mode == modeJSON {
		_ = writeJSON(o.stderr, errorDocument{Error: errorBody{Code: result.code, Message: err.Error()}})

		return
	}

	_, _ = io.WriteString(o.stderr, renderError(err, o.paint))
}

func writeJSON(w io.Writer, v any) error {
	err := json.NewEncoder(w).Encode(v)
	if err != nil {
		return fmt.Errorf("write JSON output: %w", err)
	}

	return nil
}

const (
	errorLabel       = "Error:"
	hintLabel        = "Hint:"
	itemIndent       = "  "
	alternativeShift = "    "
	sgrError         = "1;31"
	sgrAdvice        = "32"
	sgrAlternative   = "36"
)

type painter func(sgr, text string) string

func colored(sgr, text string) string { return "\x1b[" + sgr + "m" + text + "\x1b[0m" }

func uncolored(_, text string) string { return text }

type errorRenderer struct {
	out   strings.Builder
	paint painter
}

func renderError(err error, paint painter) string {
	render := errorRenderer{out: strings.Builder{}, paint: paint}
	render.labelled(statusPrefix, errorLabel, sgrError, err.Error())

	advice := adviceOf(err)
	render.alternatives(advice.Alternatives)

	for _, hint := range advice.Hints {
		render.labelled(itemIndent, hintLabel, sgrAdvice, hint)
	}

	return render.out.String()
}

func (r *errorRenderer) labelled(indent, label, sgr, text string) {
	pad := strings.Repeat(" ", len(indent)+len(label)+1)

	for i, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		switch {
		case i == 0:
			r.out.WriteString(indent + r.paint(sgr, label) + " ")
		case line != "":
			r.out.WriteString(pad)
		}

		r.out.WriteString(line)
		r.out.WriteByte('\n')
	}
}

func (r *errorRenderer) alternatives(alternatives []string) {
	switch len(alternatives) {
	case 0:
		return
	case 1:
		r.out.WriteString(itemIndent + r.paint(sgrAdvice, "Did you mean this?") + " " +
			r.paint(sgrAlternative, alternatives[0]) + "\n")

		return
	}

	r.out.WriteString(itemIndent + r.paint(sgrAdvice, "Did you mean one of these?") + "\n")

	for _, alternative := range alternatives {
		r.out.WriteString(itemIndent + alternativeShift + r.paint(sgrAlternative, alternative) + "\n")
	}
}
