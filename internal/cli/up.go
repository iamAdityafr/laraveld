package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	upName     = "up"
	onlyFlag   = "only"
	exceptFlag = "except"
	statusName = "status"
)

var (
	errPortClash   = errors.New("both listen on port")
	errUnknownKind = errors.New("unknown part kind")
)

type plannedUnit struct {
	parts   []stack.Part
	listens []endpoint
	run     func(ctx context.Context, outputs func(part string) Output, changes <-chan watch.Batch) error
}

type upFlags struct {
	only   []string
	except []string
}

func newUpCmd(env *Env) *cobra.Command {
	var flags upFlags

	cmd := new(cobra.Command)
	cmd.Use = upName + " [--" + onlyFlag + " name,...] [--" + exceptFlag + " name,...]"
	cmd.Short = "Run the whole stack in one foreground command"
	cmd.Long = "Run every part of the app's local stack at once, each as its own command would: " + serveName +
		"; " + queueName + ":<group> per queue group unless the queue connection is sync; " + wsName +
		" when the app has a websocket server; each of processes in " + devconfig.FileName + "; and " +
		stack.ViteName + ", the package.json dev script with the package manager of the lockfile, unless " +
		"processes." + stack.ViteName + " replaces it.\n\n" +
		"--" + onlyFlag + " and --" + exceptFlag + " take part names; " + queueName + " selects every group. " +
		"Every port is resolved before anything starts, and two parts on one port is an error. " +
		"A part that gives up stays down until the next change while the others run.\n" +
		"Output is prefixed with the part's name; with --json, lifecycle events are JSON lines on stdout and " +
		"the parts' output goes to stderr.\nSIGINT or SIGTERM stops every part and exits 0; a second one " +
		"kills what is left and exits 130. One " + upName + " runs per app; a second exits 1."
	cmd.Example = "  " + programName + " " + upName + "\n" +
		"  " + programName + " " + upName + " --" + exceptFlag + " " + stack.ViteName + "\n" +
		"  " + programName + " " + upName + " --" + onlyFlag + " " + serveName + "," + queueName
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return flags.run(cmd.Context(), env) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *upFlags) register(flags *pflag.FlagSet) {
	flags.StringSliceVar(&f.only, onlyFlag, nil, "run only these parts")
	flags.StringSliceVar(&f.except, exceptFlag, nil, "run every part but these")
}

func (f *upFlags) run(ctx context.Context, env *Env) error {
	app, err := env.loadApp()
	if err != nil {
		return err
	}

	lock, err := lockStack(env, app.root)
	if err != nil {
		return err
	}

	return errors.Join(f.runLocked(ctx, env, app), lock.Release())
}

func (f *upFlags) runLocked(ctx context.Context, env *Env, app loadedApp) error {
	parts, err := stack.Plan(app.project, app.cfg, f.only, f.except)
	if errors.Is(err, stack.ErrUnknownPart) {
		return &NotFoundError{Advice: Advice{}, Err: err}
	}

	if err != nil {
		return fmt.Errorf("plan the stack: %w", err)
	}

	units, err := planUnits(env, app, stack.Bundle(parts))
	if err != nil {
		return err
	}

	err = checkListeners(units)
	if err != nil {
		return err
	}

	return runStack(ctx, env, app, parts, units)
}

func lockStack(env *Env, root string) (*runtime.Lock, error) {
	home, err := runtime.StateHome(env.process.getenv)
	if err != nil {
		return nil, err
	}

	dir, err := runtime.Dir(home, root)
	if err != nil {
		return nil, err
	}

	lock, err := runtime.Acquire(dir, os.Getpid())
	if errors.Is(err, runtime.ErrLocked) {
		return nil, &ConflictError{
			Advice: Advice{Alternatives: nil, Hints: []string{"run `" + programName + " " + statusName + "` to see it"}},
			Err:    fmt.Errorf("the stack of %s: %w", root, err),
		}
	}

	return lock, err
}

func planUnits(env *Env, app loadedApp, bundles [][]stack.Part) ([]plannedUnit, error) {
	units := make([]plannedUnit, len(bundles))

	for i, parts := range bundles {
		unit, err := planUnit(env, app, parts)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", unitName(parts), err)
		}

		units[i] = unit
	}

	return units, nil
}

func planUnit(env *Env, app loadedApp, parts []stack.Part) (plannedUnit, error) {
	part := parts[0]

	switch part.Kind {
	case stack.Serve:
		plan, err := planServe(env, app, configuredServe(app.cfg.Serve))
		if err != nil {
			return plannedUnit{}, err
		}

		return singlePart(part, plan.part()), nil
	case stack.Queue:
		return planQueueUnit(env, app, parts)
	case stack.WS:
		plan, err := planWS(env, app, configuredWS())
		if err != nil {
			return plannedUnit{}, err
		}

		return singlePart(part, plan.part()), nil
	case stack.Process:
		return singlePart(part, processCommand(env, app.root, part.Name, part.Process).part()), nil
	}

	return plannedUnit{}, fmt.Errorf("%w %d", errUnknownKind, part.Kind)
}

func planQueueUnit(env *Env, app loadedApp, parts []stack.Part) (plannedUnit, error) {
	names := make([]string, len(parts))
	for i, part := range parts {
		names[i] = part.Group
	}

	groups, err := selectGroups(names, app.cfg.Queue)
	if err != nil {
		return plannedUnit{}, err
	}

	plan, err := planQueue(env, app, queueRequest{
		connection: "",
		groups:     groups,
		grace:      queueGrace,
		wake:       app.cfg.Queue.Wake,
	})
	if err != nil {
		return plannedUnit{}, err
	}

	return plannedUnit{
		parts:   parts,
		listens: nil,
		run: func(ctx context.Context, outputs func(string) Output, changes <-chan watch.Batch) error {
			return plan.run(ctx, func(group string) Output { return outputs(stack.QueuePartName(group)) }, changes)
		},
	}, nil
}

func singlePart(part stack.Part, planned plannedPart) plannedUnit {
	return plannedUnit{
		parts:   []stack.Part{part},
		listens: planned.listens,
		run: func(ctx context.Context, outputs func(string) Output, changes <-chan watch.Batch) error {
			return planned.run(ctx, outputs(part.Name), changes)
		},
	}
}

func unitName(parts []stack.Part) string {
	return strings.Join(stack.Names(parts), ", ")
}

func checkListeners(units []plannedUnit) error {
	owners := map[int]string{}

	for _, unit := range units {
		name := unitName(unit.parts)

		for _, address := range unit.listens {
			if owner, taken := owners[address.port]; taken {
				return &ConflictError{
					Advice: Advice{},
					Err:    fmt.Errorf("%s and %s %w %d", owner, name, errPortClash, address.port),
				}
			}

			owners[address.port] = name

			err := checkPortFree(address.host, address.port)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}

	return nil
}

func runStack(ctx context.Context, env *Env, app loadedApp, parts []stack.Part, planned []plannedUnit) error {
	names := stack.Names(parts)
	outputs := env.Output().forStack(names)
	lifecycle := outputs.lifecycle

	byName := make(map[string]Output, len(names))
	for _, name := range names {
		byName[name] = outputs.part(name)
	}

	outputOf := func(name string) Output { return byName[name] }

	units := make([]stack.Unit, len(planned))
	for i, unit := range planned {
		units[i] = stack.Unit{
			Parts: unit.parts,
			Run:   func(ctx context.Context, changes <-chan watch.Batch) error { return unit.run(ctx, outputOf, changes) },
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var changes <-chan watch.Batch

	if slices.ContainsFunc(parts, func(part stack.Part) bool { return part.Watch }) {
		var err error

		changes, err = app.watching().start(ctx, app.root)
		if err != nil {
			return errors.Join(err, outputs.close())
		}
	}

	lifecycle.Statusf("running %s", strings.Join(names, ", "))

	var (
		mu       sync.Mutex
		eventErr error
	)

	runErr := stack.Run(ctx, units, changes, func(event stack.Event) {
		err := lifecycle.Event(event)

		mu.Lock()
		defer mu.Unlock()

		eventErr = cmp.Or(eventErr, err)
	})

	return errors.Join(runErr, eventErr, outputs.close())
}
