package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/supervise"
)

const restartTimeout = time.Minute

var errUnknownOp = errors.New("unknown operation")

type devOwner struct {
	root    string
	command string
	parts   []runtime.Part
}

type devSession struct {
	session  *runtime.Session
	restarts chan stack.Restart
}

type partChange struct {
	name  string
	apply func(runtime.Part) runtime.Part
}

func runtimeDir(env *Env, root string) (string, error) {
	home, err := runtime.StateHome(env.process.getenv)
	if err != nil {
		return "", err
	}

	return runtime.Dir(home, root)
}

// withDevSession runs work as the command that owns owner's parts in the
// runtime directory of its app, answering control requests while it runs,
// and removes what it wrote there once work returns. A stop request ends the
// ctx work gets, while requests are answered until work returns.
func withDevSession(ctx context.Context, env *Env, owner devOwner, work func(context.Context, *devSession) error) error {
	dir, err := runtimeDir(env, owner.root)
	if err != nil {
		return err
	}

	session, err := runtime.Open(ctx, dir, runtime.State{
		Root:      owner.root,
		PID:       os.Getpid(),
		Command:   owner.command,
		StartedAt: time.Now().UTC(),
		Parts:     owner.parts,
	})
	if errors.Is(err, runtime.ErrLocked) {
		return &ConflictError{
			Advice: Advice{Alternatives: nil, Hints: []string{"run `" + programName + " " + statusName + "` to see it"}},
			Err:    fmt.Errorf("a part of %s: %w", owner.root, err),
		}
	}

	if err != nil {
		return err
	}

	dev := &devSession{session: session, restarts: make(chan stack.Restart)}
	workCtx, stop := context.WithCancel(ctx)
	defer stop()

	session.Serve(ctx, dev.handler(stop))

	return errors.Join(work(workCtx, dev), session.Close())
}

func (d *devSession) partOutputs(base func(name string) Output) partOutputs {
	logs := d.session.Logs()
	outputs := make(map[string]Output, len(logs))

	for name, log := range logs {
		outputs[name] = base(name).observedBy(d.observe).teeingChildren(log)
	}

	return func(name string) Output { return outputs[name] }
}

func (d *devSession) observe(event fmt.Stringer) error {
	change, ok := changeOf(event)
	if !ok {
		return nil
	}

	return d.session.State().Update(change.name, change.apply)
}

func (d *devSession) handler(stop context.CancelFunc) runtime.Handler {
	return func(ctx context.Context, req runtime.Request) runtime.Response {
		switch req.Op {
		case runtime.OpStop:
			stop()

			return runtime.Response{OK: true, Parts: nil, Error: nil}
		case runtime.OpRestart:
			return d.restart(ctx, req.Names)
		}

		return runtime.Failed(fmt.Errorf("%w: %w %q", runtime.ErrBadRequest, errUnknownOp, req.Op))
	}
}

func (d *devSession) restart(ctx context.Context, names []string) runtime.Response {
	state := d.session.State().State()
	if len(names) == 0 {
		names = state.Names()
	}

	for _, name := range names {
		if _, ok := state.Find(name); !ok {
			return runtime.Failed(fmt.Errorf("%w %q; parts: %s",
				runtime.ErrUnknownPart, name, strings.Join(state.Names(), ", ")))
		}
	}

	ctx, cancel := context.WithTimeout(ctx, restartTimeout)
	defer cancel()

	err := d.requestRestarts(ctx, names)
	if err != nil {
		return runtime.Failed(err)
	}

	state, err = d.session.State().Await(ctx, func(state runtime.State) bool {
		return allRunning(partsNamed(state, names))
	})
	if err != nil {
		return runtime.Failed(fmt.Errorf("restart %s: %w", strings.Join(names, ", "), err))
	}

	return runtime.Response{OK: true, Parts: partsNamed(state, names), Error: nil}
}

func (d *devSession) requestRestarts(ctx context.Context, names []string) error {
	answers := make([]chan struct{}, len(names))

	for i, name := range names {
		answers[i] = make(chan struct{})

		select {
		case d.restarts <- stack.Restart{Name: name, Done: answers[i]}:
		case <-ctx.Done():
			return fmt.Errorf("ask %s to restart: %w", name, ctx.Err())
		}
	}

	for i, answer := range answers {
		select {
		case <-answer:
		case <-ctx.Done():
			return fmt.Errorf("wait for %s to restart: %w", names[i], ctx.Err())
		}
	}

	return nil
}

func partsNamed(state runtime.State, names []string) []runtime.Part {
	parts := make([]runtime.Part, 0, len(names))

	for _, name := range names {
		if part, ok := state.Find(name); ok {
			parts = append(parts, part)
		}
	}

	return parts
}

func allRunning(parts []runtime.Part) bool {
	for _, part := range parts {
		if part.State != runtime.PhaseRunning {
			return false
		}
	}

	return true
}

func changeOf(event fmt.Stringer) (partChange, bool) {
	switch event := event.(type) {
	case supervise.Event:
		return partChange{name: event.Name, apply: supervisedChange(event)}, true
	case groupEvent:
		return queueChange(event)
	case stack.Event:
		return partChange{name: event.Name, apply: func(part runtime.Part) runtime.Part {
			return part.GiveUp(event.Error)
		}}, true
	}

	return partChange{}, false
}

func supervisedChange(event supervise.Event) func(runtime.Part) runtime.Part {
	switch event.Kind {
	case supervise.Started:
		return func(part runtime.Part) runtime.Part { return part.Start(event.PID) }
	case supervise.Restarted:
		return func(part runtime.Part) runtime.Part {
			return part.Restart(event.PID, event.At, restartReason(event))
		}
	case supervise.Exited:
		return func(part runtime.Part) runtime.Part { return part.Exit(event.Code) }
	case supervise.Backoff:
		return func(part runtime.Part) runtime.Part {
			return part.Backoff(event.At.Add(time.Duration(event.Delay)))
		}
	case supervise.GaveUp:
		return func(part runtime.Part) runtime.Part {
			return part.GiveUp(fmt.Sprintf("crashed %d times in a row", event.Crashes))
		}
	case supervise.Stopped:
		return runtime.Part.Stop
	}

	return func(part runtime.Part) runtime.Part { return part }
}

func queueChange(event groupEvent) (partChange, bool) {
	switch {
	case event.Status != nil:
		counts := runtime.QueueCounts{
			Workers:  event.Workers,
			Draining: event.Draining,
			Pending:  event.Pending,
			Reserved: event.Running,
			Delayed:  event.Status.Delayed,
		}

		return partChange{name: event.Name, apply: func(part runtime.Part) runtime.Part { return part.Measure(counts) }}, true
	case event.Kind == queue.EventPaused:
		until := event.At.Add(time.Duration(event.Delay))

		return partChange{name: event.Name, apply: func(part runtime.Part) runtime.Part { return part.Backoff(until) }}, true
	}

	return partChange{}, false
}

func restartReason(event supervise.Event) string {
	if event.Reason == supervise.ReasonChange {
		return strings.Join(event.Paths, ", ")
	}

	return string(event.Reason)
}
