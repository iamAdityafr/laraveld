package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/runtime"
)

const (
	statusName         = "status"
	waitFlag           = "wait"
	timeoutFlag        = "timeout"
	defaultWaitTimeout = time.Minute
	waitEvery          = 100 * time.Millisecond
	dialTimeout        = time.Second
	tableGap           = 2
	noValue            = "-"
)

var (
	errTimeoutWithoutWait = errors.New("--" + timeoutFlag + " needs --" + waitFlag)
	errTimeoutNotPositive = errors.New("--" + timeoutFlag + " must be positive")
	errNotAllRunning      = errors.New("not every part is running")
)

type statusFlags struct {
	wait    bool
	timeout time.Duration
}

func newStatusCmd(env *Env) *cobra.Command {
	var flags statusFlags

	cmd := new(cobra.Command)
	cmd.Use = statusName + " [--" + waitFlag + " [--" + timeoutFlag + " 60s]]"
	cmd.Short = "Show what runs for the app and in which state"
	cmd.Long = "Show every part that " + upName + ", " + serveName + ", " + queueName + ", " + wsName + " or " +
		runName + " runs for the app, from another shell: its state, pid or workers, port, restarts and the " +
		"reason of the last one. With --json, the state of every running command.\n\n" +
		"Exits 0 when every part is running, 1 when a part is not, and 4 when nothing runs for the app.\n" +
		"--" + waitFlag + " first waits until every part is running and every listening part accepts " +
		"connections, and exits 5 after --" + timeoutFlag + "."
	cmd.Example = "  " + programName + " " + statusName + "\n" +
		"  " + programName + " " + statusName + " --json\n" +
		"  " + programName + " " + upName + " & " + programName + " " + statusName + " --" + waitFlag +
		" && php artisan dusk"
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return flags.run(cmd, env) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *statusFlags) register(flags *pflag.FlagSet) {
	flags.BoolVar(&f.wait, waitFlag, false, "wait until every part runs and accepts connections")
	flags.DurationVar(&f.timeout, timeoutFlag, defaultWaitTimeout, "how long --"+waitFlag+" waits")
}

func (f *statusFlags) run(cmd *cobra.Command, env *Env) error {
	if cmd.Flags().Changed(timeoutFlag) && !f.wait {
		return usageError(cmd, errTimeoutWithoutWait)
	}

	if f.timeout <= 0 {
		return usageError(cmd, errTimeoutNotPositive)
	}

	root, dir, err := appRuntimeDir(env)
	if err != nil {
		return err
	}

	read := runtime.ReadStatus
	if f.wait {
		read = func(dir, root string) (runtime.Status, error) { return awaitReady(cmd.Context(), dir, root, f.timeout) }
	}

	status, err := read(dir, root)
	if err != nil {
		return err
	}

	if !status.Running {
		return notRunning(root)
	}

	err = env.Output().Result(status, func(w io.Writer) { writeStatus(w, status) })
	if err != nil {
		return err
	}

	stopped := notRunningParts(status.Parts())
	if len(stopped) > 0 {
		return fmt.Errorf("%w: %s", errNotAllRunning, strings.Join(stopped, ", "))
	}

	return nil
}

func appRuntimeDir(env *Env) (string, string, error) {
	root, err := env.Root()
	if err != nil {
		return "", "", err
	}

	dir, err := runtimeDir(env, root)

	return root, dir, err
}

func notRunning(root string) error {
	return &NotFoundError{
		Advice: Advice{Alternatives: nil, Hints: []string{"run `" + programName + " " + upName + "` to start it"}},
		Err:    fmt.Errorf("%s: %w", root, runtime.ErrNotRunning),
	}
}

func awaitReady(ctx context.Context, dir, root string, timeout time.Duration) (runtime.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(waitEvery)
	defer ticker.Stop()

	for {
		status, err := runtime.ReadStatus(dir, root)
		if err != nil {
			return runtime.Status{}, err
		}

		if status.Running && ready(ctx, status.Parts()) {
			return status, nil
		}

		select {
		case <-ctx.Done():
			return runtime.Status{}, &TimeoutError{
				Advice: Advice{},
				Err:    fmt.Errorf("wait %v for %s to run: %w", timeout, root, ctx.Err()),
			}
		case <-ticker.C:
		}
	}
}

func ready(ctx context.Context, parts []runtime.Part) bool {
	if len(notRunningParts(parts)) > 0 {
		return false
	}

	for _, part := range parts {
		address := part.Address()
		if address == "" {
			continue
		}

		dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
		conn, err := new(net.Dialer).DialContext(dialCtx, "tcp", address)

		cancel()

		if err != nil {
			return false
		}

		_ = conn.Close()
	}

	return true
}

func notRunningParts(parts []runtime.Part) []string {
	var names []string

	for _, part := range parts {
		if part.State != runtime.PhaseRunning {
			names = append(names, part.Name+" ("+string(part.State)+")")
		}
	}

	return names
}

func writeStatus(w io.Writer, status runtime.Status) {
	for _, state := range status.Commands {
		_, _ = fmt.Fprintf(w, "%s, pid %d, since %s\n", state.Command, state.PID, state.StartedAt.Format(time.RFC3339))
	}

	writeParts(w, status.Parts())
}

func writeParts(w io.Writer, parts []runtime.Part) {
	table := tabwriter.NewWriter(w, 0, 0, tableGap, ' ', 0)

	_, _ = fmt.Fprintln(table, "NAME\tSTATE\tPID\tPORT\tRESTARTS\tLAST")

	for _, part := range parts {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%d\t%s\n",
			part.Name, part.State, processColumn(part), orNone(part.Port), part.Restarts, lastColumn(part))
	}

	_ = table.Flush()
}

func processColumn(part runtime.Part) string {
	if part.QueueCounts != nil {
		return strconv.Itoa(part.Workers) + " workers, " + strconv.FormatInt(part.Pending, 10) + " pending"
	}

	return orNone(part.PID)
}

func lastColumn(part runtime.Part) string {
	switch {
	case part.Error != "":
		return part.Error
	case !part.NextStartAt.IsZero():
		return "next start " + part.NextStartAt.Format(time.RFC3339)
	case part.LastRestartReason != "":
		return part.LastRestartReason
	}

	return noValue
}

func orNone(n int) string {
	if n == 0 {
		return noValue
	}

	return strconv.Itoa(n)
}
