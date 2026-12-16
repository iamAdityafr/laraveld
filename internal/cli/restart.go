package cli

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/stack"
)

const (
	restartName = "restart"
	stopName    = "stop"
	stopTimeout = 2 * time.Minute
)

func newRestartCmd(env *Env) *cobra.Command {
	cmd := new(cobra.Command)
	cmd.Use = restartName + " [name...]"
	cmd.Short = "Restart parts of the running stack"
	cmd.Long = "Ask the command running the named parts, every part without names, to restart them, and " +
		"wait until they run again: a process is stopped and started, a queue group drains its workers, " +
		"a server " + serveName + " does not run itself is reloaded.\n\n" +
		"Exits 4 when nothing runs for the app or a name is not a running part."
	cmd.Example = "  " + programName + " " + restartName + "\n" +
		"  " + programName + " " + restartName + " " + serveName + "\n" +
		"  " + programName + " " + restartName + " " + stack.QueuePartName(adHocGroup) + " " + wsName
	cmd.Args = cobra.ArbitraryArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return restart(cmd.Context(), env, args) }

	return cmd
}

func restart(ctx context.Context, env *Env, names []string) error {
	root, dir, err := appRuntimeDir(env)
	if err != nil {
		return err
	}

	parts, err := runtime.Restart(ctx, dir, names)
	if err != nil {
		return controlError(root, err)
	}

	return env.Output().Result(parts, func(w io.Writer) { writeParts(w, parts) })
}

func newStopCmd(env *Env) *cobra.Command {
	cmd := new(cobra.Command)
	cmd.Use = stopName
	cmd.Short = "Stop every command running parts of the app"
	cmd.Long = "Ask every command running parts of the app to shut down as SIGTERM would, and wait until each " +
		"has exited, at most " + stopTimeout.String() + ".\n\nExits 4 when nothing runs for the app."
	cmd.Example = "  " + programName + " " + stopName + "\n" +
		"  " + programName + " -C ../shop " + stopName
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return stop(cmd.Context(), env) }

	return cmd
}

func stop(ctx context.Context, env *Env) error {
	root, dir, err := appRuntimeDir(env)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()

	err = runtime.Stop(ctx, dir)
	if err != nil {
		return controlError(root, err)
	}

	env.Output().Statusf("stopped %s", root)

	return nil
}

func controlError(root string, err error) error {
	switch {
	case errors.Is(err, runtime.ErrNotRunning):
		return notRunning(root)
	case errors.Is(err, runtime.ErrUnknownPart):
		return &NotFoundError{Advice: Advice{}, Err: err}
	}

	return err
}
