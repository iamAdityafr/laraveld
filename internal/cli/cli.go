// Package cli is laraveld's command line: one cobra command tree, one output
// contract and one table of exit codes for every command.
package cli

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/stubbedev/laraveld/internal/app"
)

type host struct {
	stdin          io.ReadCloser
	stdout         io.Writer
	stderr         io.Writer
	stdinTerminal  bool
	stdoutTerminal bool
	stderrTerminal bool
	getenv         func(key string) string
	environ        func() []string
	serveMCP       func(ctx context.Context, transport app.Transport) error
}

// Main runs laraveld with args (the arguments after the program name) on the
// given standard streams and returns the process exit code. SIGINT and
// SIGTERM cancel the context every command runs under.
func Main(args []string, stdin io.ReadCloser, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return run(ctx, args, host{
		stdin:          stdin,
		stdout:         stdout,
		stderr:         stderr,
		stdinTerminal:  isTerminal(stdin),
		stdoutTerminal: isTerminal(stdout),
		stderrTerminal: isTerminal(stderr),
		getenv:         os.Getenv,
		environ:        os.Environ,
		serveMCP:       app.RunMCP,
	})
}

func run(ctx context.Context, args []string, process host) int {
	env := newEnv(process)

	root := newRootCmd(env)
	root.SetArgs(args)
	root.SetIn(process.stdin)
	root.SetOut(process.stdout)
	root.SetErr(process.stderr)

	err := root.ExecuteContext(ctx)
	if err == nil {
		return exitOK
	}

	outcome := classify(err)
	env.Output().report(err, outcome)

	return outcome.exit
}

func isTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	if !ok {
		return false
	}

	info, err := file.Stat()

	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
