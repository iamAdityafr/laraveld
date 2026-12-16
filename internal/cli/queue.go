package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	queueName          = "queue"
	adHocGroup         = "default"
	queueGrace         = 30 * time.Second
	queuesFlag         = "queue"
	minFlag            = "min"
	maxFlag            = "max"
	jobsPerWorkerFlag  = "jobs-per-worker"
	connectionFlag     = "connection"
	artisanCommand     = "artisan"
	queueDefaultConfig = "queue.default"
)

var (
	errGroupsAndAdHoc = errors.New("group names and the ad-hoc group flags (--" + queuesFlag + ", --" + minFlag +
		", --" + maxFlag + ", --" + jobsPerWorkerFlag + ") cannot be combined")
	errNoConnection = errors.New("no queue connection: " + queueDefaultConfig + " is empty")
)

type queueFlags struct {
	queues        []string
	min           int
	max           int
	jobsPerWorker int
	connection    string
	noWatch       bool
	grace         time.Duration
}

type namedGroup struct {
	name string
	cfg  devconfig.Group
}

type queuePlan struct {
	root    string
	project *laravel.Project
	groups  []queue.Group
	workers queue.Workers
	include []string
	exclude []string
	grace   time.Duration
}

func newQueueCmd(env *Env) *cobra.Command {
	var flags queueFlags

	defaults := devconfig.DefaultGroup()

	cmd := new(cobra.Command)
	cmd.Use = queueName + " [group...]"
	cmd.Short = "Run queue workers, scaled to the backlog and down to zero"
	cmd.Long = "Run queue:work workers per queue group, as many as the backlog needs and none while idle.\n\n" +
		"With group names, run those groups of " + devconfig.FileName + "; without, all of its groups, or with none " +
		"configured one group " + strconv.Quote(adHocGroup) + " on the connection's default queue.\n" +
		"--" + queuesFlag + ", --" + minFlag + ", --" + maxFlag + " and --" + jobsPerWorkerFlag +
		" define one ad-hoc group " + strconv.Quote(adHocGroup) + " instead.\n\n" +
		"A code change drains every worker (it finishes its current job) unless --" + noWatchFlag + ". " +
		"Workers get " + childMarker + ".\nSIGINT or SIGTERM sends SIGTERM to every worker, waits --" + graceFlag +
		", kills what is left and exits 0."
	cmd.Example = "  " + programName + " " + queueName + "\n" +
		"  " + programName + " " + queueName + " default mail\n" +
		"  " + programName + " " + queueName + " --" + queuesFlag + " default,mail --" + maxFlag + " 3"
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd, env, args) }

	flags.register(cmd.Flags(), defaults)

	return cmd
}

func (f *queueFlags) register(flags *pflag.FlagSet, defaults devconfig.Group) {
	flags.StringSliceVar(&f.queues, queuesFlag, nil,
		"ad-hoc group: comma-separated queues in priority order; default: the connection's queue")
	flags.IntVar(&f.min, minFlag, defaults.Min, "ad-hoc group: workers kept while idle")
	flags.IntVar(&f.max, maxFlag, defaults.Max, "ad-hoc group: upper bound on workers")
	flags.IntVar(&f.jobsPerWorker, jobsPerWorkerFlag, defaults.JobsPerWorker,
		"ad-hoc group: pending jobs that justify one worker")
	flags.StringVar(&f.connection, connectionFlag, "",
		"the queue connection; default: queue.connection of "+devconfig.FileName+", else the app's "+queueDefaultConfig)
	flags.BoolVar(&f.noWatch, noWatchFlag, false, "do not drain workers on code changes")
	flags.DurationVar(&f.grace, graceFlag, queueGrace, "how long shutdown waits after SIGTERM before SIGKILL")
}

func (f *queueFlags) run(cmd *cobra.Command, env *Env, args []string) error {
	if f.grace < 0 {
		return usageError(cmd, errNegativeGrace)
	}

	plan, err := f.plan(cmd, env, args)
	if err != nil {
		return err
	}

	return runQueue(cmd.Context(), env, plan)
}

func (f *queueFlags) plan(cmd *cobra.Command, env *Env, args []string) (queuePlan, error) {
	adHoc := slices.ContainsFunc([]string{queuesFlag, minFlag, maxFlag, jobsPerWorkerFlag}, cmd.Flags().Changed)
	if adHoc && len(args) > 0 {
		return queuePlan{}, usageError(cmd, errGroupsAndAdHoc)
	}

	root, err := env.Root()
	if err != nil {
		return queuePlan{}, err
	}

	cfg, _, err := devconfig.Load(root, env.EnvName())
	if err != nil {
		return queuePlan{}, fmt.Errorf("load %s: %w", devconfig.FileName, err)
	}

	named := []namedGroup{{name: adHocGroup, cfg: f.adHoc(cmd.Flags())}}
	if !adHoc {
		named, err = selectGroups(args, cfg.Queue)
		if err != nil {
			return queuePlan{}, err
		}
	}

	php, err := phpCommand(env.process.getenv, cfg.PHP)
	if err != nil {
		return queuePlan{}, err
	}

	project := laravel.New(root, laravel.Options{EnvName: env.EnvName(), PHPBin: "", Cache: nil})

	connName := cmp.Or(f.connection, cfg.Queue.Connection, project.ConfigString(queueDefaultConfig, ""))
	if connName == "" {
		return queuePlan{}, errNoConnection
	}

	conn, err := queue.LoadConnection(project, connName)
	if err != nil {
		return queuePlan{}, err
	}

	groups := make([]queue.Group, len(named))
	for i, group := range named {
		groups[i], err = queue.NewGroup(group.name, group.cfg, conn)
		if err != nil && adHoc {
			return queuePlan{}, usageError(cmd, err)
		}

		if err != nil {
			return queuePlan{}, fmt.Errorf("%s: %w", devconfig.FileName, err)
		}
	}

	command := cfg.Queue.Worker
	if command == nil {
		command = slices.Concat(php, devconfig.Command{artisanCommand})
	}

	include := withEnvOverlay(cfg.Watch.Include, env.EnvName())
	if f.noWatch {
		include = nil
	}

	return queuePlan{
		root:    root,
		project: project,
		groups:  groups,
		workers: queue.Workers{Command: command, Connection: conn, EnvName: env.EnvName()},
		include: include,
		exclude: cfg.Watch.Exclude,
		grace:   f.grace,
	}, nil
}

func selectGroups(args []string, cfg devconfig.Queue) ([]namedGroup, error) {
	if len(args) == 0 && len(cfg.Groups) == 0 {
		return []namedGroup{{name: adHocGroup, cfg: devconfig.DefaultGroup()}}, nil
	}

	if len(args) == 0 {
		args = slices.Sorted(maps.Keys(cfg.Groups))
	}

	groups := make([]namedGroup, 0, len(args))

	for _, name := range args {
		if slices.ContainsFunc(groups, func(g namedGroup) bool { return g.name == name }) {
			continue
		}

		group, err := cfg.Group(name)
		if errors.Is(err, devconfig.ErrUnknownGroup) {
			return nil, &NotFoundError{Advice: Advice{}, Err: err}
		}

		if err != nil {
			return nil, fmt.Errorf("queue group %q: %w", name, err)
		}

		groups = append(groups, namedGroup{name: name, cfg: group})
	}

	return groups, nil
}

func (f *queueFlags) adHoc(flags *pflag.FlagSet) devconfig.Group {
	group := devconfig.DefaultGroup()

	if flags.Changed(queuesFlag) {
		group.Queues = f.queues
	}

	group.Min, group.Max, group.JobsPerWorker = f.min, f.max, f.jobsPerWorker

	return group
}

type queueOutput struct {
	mu      sync.Mutex
	out     Output
	err     error
	lastErr string
}

func (o *queueOutput) event(event queue.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.err = cmp.Or(o.err, o.out.Event(event))
}

func (o *queueOutput) probeFailed(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if err.Error() == o.lastErr {
		return
	}

	o.lastErr = err.Error()
	o.out.Statusf("%s: %v", queueName, err)
}

func (o *queueOutput) probeRecovered() {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.lastErr = ""
}

type groupRun struct {
	group    queue.Group
	scaler   *queue.Scaler
	readings chan queue.Reading
	drains   chan struct{}
	every    int
}

type poller struct {
	probe    queue.Probe
	runs     []groupRun
	shortest time.Duration
	out      *queueOutput
}

func runQueue(ctx context.Context, env *Env, plan queuePlan) error {
	probe, err := queue.NewProbe(ctx, plan.project, plan.workers.Connection)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var changes <-chan watch.Batch
	if plan.include != nil {
		changes, err = watchChanges(ctx, plan.root, plan.include, plan.exclude)
		if err != nil {
			return errors.Join(err, probe.Close())
		}
	}

	output := env.Output()
	out := &queueOutput{mu: sync.Mutex{}, out: output, err: nil, lastErr: ""}
	spec := procgroup.Spec{
		Argv:   nil,
		Dir:    plan.root,
		Env:    plan.workers.Env(append(env.process.environ(), childMarker)),
		Stdout: output.ChildStdout(),
		Stderr: output.ChildStderr(),
	}
	shortest := slices.MinFunc(plan.groups, func(a, b queue.Group) int { return cmp.Compare(a.Poll(), b.Poll()) }).Poll()
	runs := newGroupRuns(plan, queue.Deps{Start: starter(spec), Now: time.Now, Emit: out.event}, shortest)

	errs := make([]error, len(runs))

	var wg sync.WaitGroup

	for i, run := range runs {
		wg.Go(func() {
			errs[i] = errors.Join(run.scaler.Run(ctx, run.readings, run.drains), run.scaler.Shutdown(plan.grace))
			if errs[i] != nil {
				cancel()
			}
		})
	}

	pollErr := poller{probe: probe, runs: runs, shortest: shortest, out: out}.run(ctx, changes)

	cancel()
	wg.Wait()

	return errors.Join(pollErr, errors.Join(errs...), out.err, probe.Close())
}

func starter(spec procgroup.Spec) func([]string) (queue.Process, error) {
	return func(argv []string) (queue.Process, error) {
		spec.Argv = argv

		group, err := procgroup.Start(spec)
		if err != nil {
			return nil, err
		}

		return group, nil
	}
}

func newGroupRuns(plan queuePlan, deps queue.Deps, shortest time.Duration) []groupRun {
	runs := make([]groupRun, len(plan.groups))
	for i, group := range plan.groups {
		runs[i] = groupRun{
			group:    group,
			scaler:   queue.NewScaler(group, plan.workers, deps),
			readings: make(chan queue.Reading),
			drains:   make(chan struct{}, 1),
			every:    max(1, int(group.Poll()/shortest)),
		}
	}

	return runs
}

func (p poller) run(ctx context.Context, changes <-chan watch.Batch) error {
	ticker := time.NewTicker(p.shortest)
	defer ticker.Stop()

	p.poll(ctx, 0)

	for tick := 1; ; {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			p.poll(ctx, tick)
			tick++
		case batch, ok := <-changes:
			if !ok {
				changes = nil

				continue
			}

			if batch.Err != nil {
				return fmt.Errorf("watch for changes: %w", batch.Err)
			}

			p.drainAll()
		}
	}
}

func (p poller) drainAll() {
	for _, run := range p.runs {
		select {
		case run.drains <- struct{}{}:
		default:
		}
	}
}

func (p poller) poll(ctx context.Context, tick int) {
	due := slices.DeleteFunc(slices.Clone(p.runs), func(run groupRun) bool { return tick%run.every != 0 })

	var names []string

	for _, run := range due {
		for _, name := range run.group.Queues() {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, p.shortest)
	depths, err := p.probe.Depths(probeCtx, names, time.Now())

	cancel()

	if ctx.Err() != nil {
		return
	}

	if err != nil {
		p.out.probeFailed(err)
	} else {
		p.out.probeRecovered()
	}

	byQueue := make(map[string]queue.Depth, len(depths))
	for _, depth := range depths {
		byQueue[depth.Queue] = depth
	}

	for _, run := range due {
		reading := queue.Reading{Depths: nil, Err: err}
		if err == nil {
			reading.Depths = depthsOf(run.group.Queues(), byQueue)
		}

		select {
		case run.readings <- reading:
		case <-ctx.Done():
			return
		}
	}
}

func depthsOf(names []string, byQueue map[string]queue.Depth) []queue.Depth {
	depths := make([]queue.Depth, len(names))
	for i, name := range names {
		depths[i] = byQueue[name]
	}

	return depths
}
