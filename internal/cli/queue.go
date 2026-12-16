package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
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
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	queueName         = stack.QueueName
	adHocGroup        = stack.DefaultQueueGroup
	queueGrace        = 30 * time.Second
	queuesFlag        = "queue"
	minFlag           = "min"
	maxFlag           = "max"
	jobsPerWorkerFlag = "jobs-per-worker"
	connectionFlag    = "connection"
)

var (
	errGroupsAndAdHoc = errors.New("group names and the ad-hoc group flags (--" + queuesFlag + ", --" + minFlag +
		", --" + maxFlag + ", --" + jobsPerWorkerFlag + ") cannot be combined")
	errNoConnection = errors.New("no queue connection: " + stack.QueueDefaultKey + " is empty")

	adHocFlagPointers = map[string]string{
		devconfig.PointerQueues:        queuesFlag,
		devconfig.PointerMin:           minFlag,
		devconfig.PointerMax:           maxFlag,
		devconfig.PointerJobsPerWorker: jobsPerWorkerFlag,
	}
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

type queueRequest struct {
	connection string
	groups     []namedGroup
	grace      time.Duration
}

type queuePlan struct {
	project *laravel.Project
	groups  []queue.Group
	workers queue.Workers
	spec    procgroup.Spec
	starts  *groupSet
	grace   time.Duration
}

type groupEvent struct {
	queue.Event

	Name string `json:"name"`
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
		"the queue connection; default: queue.connection of "+devconfig.FileName+", else the app's "+stack.QueueDefaultKey)
	flags.BoolVar(&f.noWatch, noWatchFlag, false, "do not drain workers on code changes")
	flags.DurationVar(&f.grace, graceFlag, queueGrace, "how long shutdown waits after SIGTERM before SIGKILL")
}

func (f *queueFlags) run(cmd *cobra.Command, env *Env, args []string) error {
	if f.grace < 0 {
		return usageError(cmd, errNegativeGrace)
	}

	adHoc := slices.ContainsFunc([]string{queuesFlag, minFlag, maxFlag, jobsPerWorkerFlag}, cmd.Flags().Changed)
	if adHoc && len(args) > 0 {
		return usageError(cmd, errGroupsAndAdHoc)
	}

	app, err := env.loadApp()
	if err != nil {
		return err
	}

	named := []namedGroup{{name: adHocGroup, cfg: f.adHoc(cmd.Flags())}}
	if !adHoc {
		named, err = selectGroups(args, app.cfg.Queue)
		if err != nil {
			return err
		}
	}

	plan, err := planQueue(env, app, queueRequest{connection: f.connection, groups: named, grace: f.grace})
	if err != nil && adHoc {
		return flagError(cmd, err, adHocFlagPointers)
	}

	if err != nil {
		return err
	}

	watching := app.watching()
	if f.noWatch {
		watching = watchSet{include: nil, exclude: nil}
	}

	return runPart(cmd.Context(), env, app.root, watching, plan.part())
}

func planQueue(env *Env, app loadedApp, req queueRequest) (queuePlan, error) {
	connName := cmp.Or(req.connection, stack.QueueConnection(app.project, app.cfg.Queue))
	if connName == "" {
		return queuePlan{}, errNoConnection
	}

	conn, err := queue.LoadConnection(app.project, connName)
	if err != nil {
		return queuePlan{}, err
	}

	groups := make([]queue.Group, len(req.groups))
	for i, group := range req.groups {
		groups[i], err = queue.NewGroup(group.name, group.cfg, conn)
		if err != nil {
			return queuePlan{}, fmt.Errorf("%s: %w", devconfig.FileName, err)
		}
	}

	command := app.cfg.Queue.Worker
	if command == nil {
		command = laravel.ArtisanCommand(app.php)
	}

	workers := queue.Workers{Command: command, Connection: conn, EnvName: env.EnvName()}
	spec := childSpec(env, app.root, nil, nil)
	spec.Env = workers.Env(spec.Env)

	return queuePlan{
		project: app.project,
		groups:  groups,
		workers: workers,
		spec:    spec,
		starts:  env.process.groups,
		grace:   req.grace,
	}, nil
}

func selectGroups(args []string, cfg devconfig.Queue) ([]namedGroup, error) {
	if len(args) == 0 {
		args = stack.QueueGroups(cfg)
	}

	groups := make([]namedGroup, 0, len(args))

	for _, name := range args {
		if slices.ContainsFunc(groups, func(g namedGroup) bool { return g.name == name }) {
			continue
		}

		group, err := queueGroup(cfg, name)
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

func queueGroup(cfg devconfig.Queue, name string) (devconfig.Group, error) {
	if len(cfg.Groups) == 0 && name == stack.DefaultQueueGroup {
		return devconfig.DefaultGroup(), nil
	}

	return cfg.Group(name)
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

	o.err = cmp.Or(o.err, o.out.Event(groupEvent{Event: event, Name: stack.QueuePartName(event.Group)}))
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

func (p queuePlan) part() plannedPart {
	return plannedPart{listens: nil, run: p.run}
}

func (p queuePlan) run(ctx context.Context, output Output, changes <-chan watch.Batch) error {
	probe, err := queue.NewProbe(ctx, p.project, p.workers.Connection)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	out := &queueOutput{mu: sync.Mutex{}, out: output, err: nil, lastErr: ""}
	spec := p.spec
	spec.Stdout = output.ChildStdout()
	spec.Stderr = output.ChildStderr()
	shortest := slices.MinFunc(p.groups, func(a, b queue.Group) int { return cmp.Compare(a.Poll(), b.Poll()) }).Poll()
	runs := p.groupRuns(queue.Deps{Start: p.starter(spec), Now: time.Now, Emit: out.event}, shortest)

	errs := make([]error, len(runs))

	var wg sync.WaitGroup

	for i, run := range runs {
		wg.Go(func() {
			errs[i] = errors.Join(run.scaler.Run(ctx, run.readings, run.drains), run.scaler.Shutdown(p.grace))
			if errs[i] != nil {
				cancel()
			}
		})
	}

	pollErr := poller{probe: probe, runs: runs, shortest: shortest, out: out}.run(ctx, changes)

	cancel()
	wg.Wait()

	stopErrs := make([]error, len(p.groups))
	for i, group := range p.groups {
		stopErrs[i] = output.Event(stoppedEvent(stack.QueuePartName(group.Name())))
	}

	return errors.Join(pollErr, errors.Join(errs...), out.err, errors.Join(stopErrs...), probe.Close())
}

func (p queuePlan) starter(spec procgroup.Spec) func([]string) (queue.Process, error) {
	return func(argv []string) (queue.Process, error) {
		spec.Argv = argv

		group, err := p.starts.start(spec)
		if err != nil {
			return nil, err
		}

		return group, nil
	}
}

func (p queuePlan) groupRuns(deps queue.Deps, shortest time.Duration) []groupRun {
	runs := make([]groupRun, len(p.groups))
	for i, group := range p.groups {
		runs[i] = groupRun{
			group:    group,
			scaler:   queue.NewScaler(group, p.workers, deps),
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
