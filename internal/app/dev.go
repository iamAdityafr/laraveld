package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
)

const (
	devStartCommand      = "laraveld up"
	doctorCheckWorkers   = "queue_workers"
	devRestartNamesKey   = "names"
	devLogNameKey        = "name"
	devRestartTimeout    = toolCallTimeout - 5*time.Second
	devNoLogs            = "No dev logs: nothing runs for this app, or it exited cleanly."
	devUnknownLogMessage = "Refused: no dev log named "
)

type stoppedStack struct {
	Running bool   `json:"running"`
	Root    string `json:"root"`
	Start   string `json:"start"`
}

type queueBacklog struct {
	connection string
	pending    int64
}

type backlogReader func(ctx context.Context) (queueBacklog, error)

func devDir(ctx context.Context, req *mcp.CallToolRequest) (*laravel.Project, string, error) {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return nil, "", err
	}

	dir, err := runtimeDirOf(ctx, proj)

	return proj, dir, err
}

func runtimeDirOf(ctx context.Context, proj *laravel.Project) (string, error) {
	env, err := toolEnvFromCtx(ctx)
	if err != nil {
		return "", err
	}

	return runtime.Dir(env.cfg.StateHome, proj.Root())
}

func devStatus(ctx context.Context, req *mcp.CallToolRequest, _ map[string]any) (toolResult, error) {
	proj, dir, err := devDir(ctx, req)
	if err != nil {
		return toolResult{}, err
	}

	return devStatusOf(ctx, dir, proj.Root())
}

func devStatusOf(ctx context.Context, dir, root string) (toolResult, error) {
	status, err := runtime.ReadStatus(dir, root)
	if err != nil {
		return toolResult{}, err
	}

	if !status.Running {
		return jsonResult(ctx, stoppedStack{Running: false, Root: root, Start: startCommand(root)}), nil
	}

	return jsonResult(ctx, status), nil
}

func startCommand(root string) string {
	return strings.Replace(devStartCommand, " ", " -C "+strconv.Quote(root)+" ", 1)
}

func devRestart(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, dir, err := devDir(ctx, req)
	if err != nil {
		return toolResult{}, err
	}

	return devRestartOf(ctx, dir, proj.Root(), argStrSlice(args, devRestartNamesKey))
}

func devRestartOf(ctx context.Context, dir, root string, names []string) (toolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, devRestartTimeout)
	defer cancel()

	parts, err := runtime.Restart(ctx, dir, names)

	switch {
	case errors.Is(err, runtime.ErrNotRunning):
		return toolErrResult("Nothing runs for " + root + "; start it with `" + startCommand(root) + "`."), nil
	case errors.Is(err, runtime.ErrUnknownPart):
		return toolErrResult("Refused: " + err.Error()), nil
	case err != nil:
		return toolResult{}, err
	}

	return jsonResult(ctx, parts), nil
}

func devLog(dir string, args map[string]any) (toolResult, error) {
	names, err := runtime.LogNames(dir)
	if err != nil {
		return toolResult{}, err
	}

	if len(names) == 0 {
		return textResult(devNoLogs), nil
	}

	if name := argString(args, devLogNameKey); name != "" {
		if !slices.Contains(names, name) {
			return toolErrResult(devUnknownLogMessage + strconv.Quote(name) + " (have: " + strings.Join(names, ", ") + ")."), nil
		}

		names = []string{name}
	}

	limit := argClampInt(args, "limit", logDefaultLimit, logMaxLimit)

	var out []string

	for _, name := range names {
		tail, lines, err := runtime.OpenTail(dir, name, limit)
		if err != nil {
			return toolResult{}, err
		}

		err = tail.Close()
		if err != nil {
			return toolResult{}, err
		}

		for _, line := range lines {
			if len(names) > 1 {
				line = stack.Prefixed(name, line)
			}

			out = append(out, line)
		}
	}

	return textResult(strings.Join(out, "\n")), nil
}

func queueWorkersCheck(ctx context.Context, status runtime.Status, backlog backlogReader) doctorCheck {
	var groups []string

	for _, part := range status.Parts() {
		if stack.IsQueuePart(part.Name) && part.State != runtime.PhaseGaveUp && part.State != runtime.PhaseStopped {
			groups = append(groups, part.Name)
		}
	}

	if len(groups) > 0 {
		return doctorCheck{doctorCheckWorkers, statusOK, "running: " + strings.Join(groups, ", ")}
	}

	read, err := backlog(ctx)
	if err != nil {
		return doctorCheck{doctorCheckWorkers, statusSkip, err.Error()}
	}

	if read.pending == 0 {
		return doctorCheck{doctorCheckWorkers, statusOK, "no jobs pending on " + read.connection}
	}

	return doctorCheck{doctorCheckWorkers, statusWarn, fmt.Sprintf(
		"%d job(s) pending on %s and no worker group runs — run `laraveld queue` or `%s`",
		read.pending, read.connection, devStartCommand)}
}

func probeBacklog(proj *laravel.Project) backlogReader {
	return func(ctx context.Context) (queueBacklog, error) {
		cfg, _, err := devconfig.Load(proj.Root(), "")
		if err != nil {
			return queueBacklog{}, err
		}

		conn, err := queue.LoadConnection(proj, stack.QueueConnection(proj, cfg.Queue))
		if err != nil {
			return queueBacklog{}, err
		}

		var queues []string

		for _, name := range stack.QueueGroups(cfg.Queue) {
			group, err := stack.QueueGroup(cfg.Queue, name)
			if err != nil {
				return queueBacklog{}, err
			}

			resolved, err := queue.NewGroup(name, group, conn)
			if err != nil {
				return queueBacklog{}, err
			}

			queues = append(queues, resolved.Queues()...)
		}

		slices.Sort(queues)
		queues = slices.Compact(queues)

		probe, err := queue.NewProbe(ctx, proj, conn)
		if err != nil {
			return queueBacklog{}, err
		}

		depths, err := probe.Depths(ctx, queues, time.Now())

		err = errors.Join(err, probe.Close())
		if err != nil {
			return queueBacklog{}, err
		}

		backlog := queueBacklog{connection: conn.Name(), pending: 0}
		for _, depth := range depths {
			backlog.pending += depth.Pending
		}

		return backlog, nil
	}
}
