package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	childMarker  = "LARAVELD=1"
	defaultGrace = 5 * time.Second
	watchFlag    = "watch"
	noWatchFlag  = "no-watch"
	nameFlag     = "name"
	graceFlag    = "grace"
	noWatchUsage = "do not watch files; restart only after a crash"
)

var (
	errNoChildCommand  = errors.New("expected -- <command> [args...]")
	errWatchAndNoWatch = errors.New("--" + watchFlag + " and --" + noWatchFlag + " cannot be combined")
	errNegativeGrace   = errors.New("--" + graceFlag + " must not be negative")
)

type runFlags struct {
	watch   []string
	noWatch bool
	name    string
	grace   time.Duration
}

type supervisedCommand struct {
	name     string
	argv     []string
	env      []string
	watch    []string
	exclude  []string
	onChange func(context.Context, watch.Batch, *procgroup.Group) supervise.Action
	grace    time.Duration
}

func newRunCmd(env *Env) *cobra.Command {
	var flags runFlags

	cmd := new(cobra.Command)
	cmd.Use = "run [flags] -- <command> [args...]"
	cmd.Short = "Keep a command running, restarting it on code changes"
	cmd.Long = "Run a command in the Laravel app's root as its own process group and keep it running: restart it " +
		"when the app's files change, and after a crash with a growing delay.\n" +
		"After repeated crashes it waits for the next change, or without watching exits 1.\n\n" +
		"The command gets the caller's environment plus " + childMarker + ". By default it watches " +
		strings.Join(watch.LaravelDefaults.Include, ", ") + ", and " + laravel.EnvOverlay("<name>") +
		" with --env.\nSIGINT or SIGTERM stops the whole group, waiting --" + graceFlag +
		" before SIGKILL, and exits 0."
	cmd.Example = "  " + programName + " run -- php artisan schedule:work\n" +
		"  " + programName + " run -- php artisan horizon\n" +
		"  " + programName + " run --watch app --watch config -- php artisan app:consume-events"
	cmd.Args = childCommandArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd, env, args) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *runFlags) register(flags *pflag.FlagSet) {
	flags.StringArrayVar(&f.watch, watchFlag, nil,
		"watch this path relative to the app root instead of the default set; repeatable")
	flags.BoolVar(&f.noWatch, noWatchFlag, false, noWatchUsage)
	flags.StringVar(&f.name, nameFlag, "", "name in status lines and events; default: the command's base name")
	flags.DurationVar(&f.grace, graceFlag, defaultGrace, "how long a stop waits after SIGTERM before SIGKILL")
}

func (f *runFlags) run(cmd *cobra.Command, env *Env, argv []string) error {
	if f.noWatch && len(f.watch) > 0 {
		return usageError(cmd, errWatchAndNoWatch)
	}

	if f.grace < 0 {
		return usageError(cmd, errNegativeGrace)
	}

	return superviseCommand(cmd.Context(), env, supervisedCommand{
		name:     cmp.Or(f.name, filepath.Base(argv[0])),
		argv:     argv,
		env:      nil,
		watch:    f.include(env.EnvName()),
		exclude:  watch.LaravelDefaults.Exclude,
		onChange: nil,
		grace:    f.grace,
	})
}

func (f *runFlags) include(envName string) []string {
	switch {
	case f.noWatch:
		return nil
	case len(f.watch) > 0:
		return f.watch
	default:
		return withEnvOverlay(watch.LaravelDefaults.Include, envName)
	}
}

func childCommandArgs(cmd *cobra.Command, args []string) error {
	if cmd.ArgsLenAtDash() != 0 || len(args) == 0 {
		return usageError(cmd, errNoChildCommand)
	}

	return nil
}

func withEnvOverlay(include []string, envName string) []string {
	if envName == "" {
		return include
	}

	return append(slices.Clip(include), laravel.EnvOverlay(envName))
}

func superviseCommand(ctx context.Context, env *Env, command supervisedCommand) error {
	root, err := env.Root()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var changes <-chan watch.Batch
	if command.watch != nil {
		changes, err = watchChanges(ctx, root, command.watch, command.exclude)
		if err != nil {
			return err
		}
	}

	out := env.Output()

	var eventErr error

	runErr := supervise.Run(ctx, supervise.Process{
		Name:     command.name,
		Start:    startGroup(childSpec(env, root, command.argv, command.env)),
		Stderr:   out.ChildStderr(),
		Changes:  changes,
		OnChange: command.onChange,
		Grace:    command.grace,
		Events:   func(event supervise.Event) { eventErr = cmp.Or(eventErr, out.Event(event)) },
	})

	return errors.Join(runErr, eventErr)
}

func childSpec(env *Env, root string, argv, extraEnv []string) procgroup.Spec {
	return procgroup.Spec{
		Argv:   argv,
		Dir:    root,
		Env:    slices.Concat(env.process.environ(), extraEnv, []string{childMarker}),
		Stdout: env.Output().ChildStdout(),
		Stderr: nil,
	}
}

func watchChanges(ctx context.Context, root string, include, exclude []string) (<-chan watch.Batch, error) {
	changes, err := watch.Start(ctx, watch.Options{
		Root:     root,
		Include:  include,
		Exclude:  exclude,
		Debounce: watch.LaravelDefaults.Debounce,
	})
	if err != nil {
		return nil, fmt.Errorf("watch %s: %w", root, err)
	}

	return changes, nil
}

func startGroup(spec procgroup.Spec) func(context.Context, io.Writer) (*procgroup.Group, error) {
	return func(_ context.Context, stderr io.Writer) (*procgroup.Group, error) {
		spec.Stderr = stderr

		return procgroup.Start(spec)
	}
}
