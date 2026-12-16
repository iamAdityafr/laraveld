package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
)

const (
	logsName        = "logs"
	followFlag      = "follow"
	linesFlag       = "lines"
	defaultLogLines = 100
	followEvery     = 200 * time.Millisecond
)

var errNoLogs = errors.New("no logs: nothing ran for this app, or it exited cleanly")

type logsFlags struct {
	follow bool
	lines  int
}

type logLine struct {
	Name     string `json:"name"`
	Line     string `json:"line"`
	prefixed bool
}

type partTail struct {
	name string
	tail *runtime.Tail
}

func (l logLine) String() string {
	if !l.prefixed {
		return l.Line
	}

	return stack.Prefixed(l.Name, l.Line)
}

func newLogsCmd(env *Env) *cobra.Command {
	var flags logsFlags

	cmd := new(cobra.Command)
	cmd.Use = logsName + " [name]"
	cmd.Short = "Show the output of the app's running parts"
	cmd.Long = "Show the last output of one part, or of every part with each line prefixed by the part's name. " +
		"Each part keeps its newest " + strconv.Itoa(runtime.LogSize>>20) + " MiB.\n\n" +
		"After a command was killed, the output it left stays until the part runs again; after a clean exit " +
		"nothing is left and " + logsName + " exits 4.\n-f keeps printing new output until interrupted. With " +
		"--json, each line is a JSON object with the part's name."
	cmd.Example = "  " + programName + " " + logsName + "\n" +
		"  " + programName + " " + logsName + " " + serveName + " -f\n" +
		"  " + programName + " " + logsName + " " + stack.QueuePartName(adHocGroup) + " -n 20"
	cmd.Args = maxOneArg
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd.Context(), env, args) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *logsFlags) register(flags *pflag.FlagSet) {
	flags.BoolVarP(&f.follow, followFlag, "f", false, "keep printing new output")
	flags.IntVarP(&f.lines, linesFlag, "n", defaultLogLines, "how many of the last lines to show per part")
}

func maxOneArg(cmd *cobra.Command, args []string) error {
	err := cobra.MaximumNArgs(1)(cmd, args)
	if err != nil {
		return usageError(cmd, err)
	}

	return nil
}

func (f *logsFlags) run(ctx context.Context, env *Env, args []string) error {
	root, dir, err := appRuntimeDir(env)
	if err != nil {
		return err
	}

	names, err := runtime.LogNames(dir)
	if err != nil {
		return err
	}

	if len(names) == 0 {
		return &NotFoundError{Advice: Advice{}, Err: fmt.Errorf("%s: %w", root, errNoLogs)}
	}

	if len(args) > 0 {
		if !slices.Contains(names, args[0]) {
			return &NotFoundError{
				Advice: Advice{Alternatives: names, Hints: nil},
				Err:    fmt.Errorf("%w %q; parts with logs: %s", runtime.ErrUnknownPart, args[0], strings.Join(names, ", ")),
			}
		}

		names = args
	}

	tails, err := f.print(env.Output(), dir, names)
	if err != nil {
		return err
	}

	if f.follow {
		err = follow(ctx, env.Output(), tails, len(names) > 1)
	}

	return errors.Join(err, closeTails(tails))
}

func (f *logsFlags) print(out Output, dir string, names []string) ([]partTail, error) {
	tails := make([]partTail, 0, len(names))
	prefixed := len(names) > 1

	for _, name := range names {
		tail, lines, err := runtime.OpenTail(dir, name, f.lines)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return nil, errors.Join(err, closeTails(tails))
		}

		tails = append(tails, partTail{name: name, tail: tail})

		for _, line := range lines {
			err = out.Line(logLine{Name: name, Line: line, prefixed: prefixed})
			if err != nil {
				return nil, errors.Join(err, closeTails(tails))
			}
		}
	}

	return tails, nil
}

func follow(ctx context.Context, out Output, tails []partTail, prefixed bool) error {
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)

	errs := make([]error, len(tails))

	for i, tail := range tails {
		wg.Go(func() {
			errs[i] = tail.tail.Follow(ctx, followEvery, func(line string) error {
				mu.Lock()
				defer mu.Unlock()

				return out.Line(logLine{Name: tail.name, Line: line, prefixed: prefixed})
			})
		})
	}

	wg.Wait()

	return errors.Join(errs...)
}

func closeTails(tails []partTail) error {
	errs := make([]error, len(tails))
	for i, tail := range tails {
		errs[i] = tail.tail.Close()
	}

	return errors.Join(errs...)
}
