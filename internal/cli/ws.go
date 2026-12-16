package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/ws"
)

const (
	wsName    = "ws"
	debugFlag = "debug"
)

type wsFlags struct {
	host    string
	port    int
	debug   bool
	noWatch bool
}

func newWSCmd(env *Env) *cobra.Command {
	var flags wsFlags

	cmd := new(cobra.Command)
	cmd.Use = wsName + " [flags] [-- extra server args...]"
	cmd.Short = "Run the app's websocket server and restart it on change"
	cmd.Long = "Run the app's websocket server as its own process group and restart it on every code, .env or " +
		"dependency change, and after a crash with a growing delay. Connected clients reconnect by themselves.\n\n" +
		"The server is ws.run from " + devconfig.FileName + ", with {host} and {port} replaced and the port in $" +
		serve.PortVar + ", else Laravel Reverb when laravel/reverb is installed.\n" +
		"The host is --" + hostFlag + ", else " + ws.HostEnv + ", else " + defaultHost + ". The port is --" +
		portFlag + ", else $" + serve.PortVar + ", else " + ws.PortEnv + ", else " + strconv.Itoa(ws.DefaultPort) +
		"; both set where the server listens, not REVERB_PORT that clients connect to. " +
		phpEnv + " overrides the PHP command."
	cmd.Example = "  " + programName + " " + wsName + "\n" +
		"  " + programName + " " + wsName + " --" + portFlag + " 6001 --" + debugFlag + "\n" +
		"  " + programName + " " + wsName + " -- --hostname=localhost"
	cmd.Args = extraServerArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd, env, args) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *wsFlags) register(flags *pflag.FlagSet) {
	flags.StringVar(&f.host, hostFlag, "",
		"the address to listen on; when unset, "+ws.HostEnv+", else "+defaultHost)
	flags.IntVar(&f.port, portFlag, 0,
		"the port to listen on; when unset, $"+serve.PortVar+", else "+ws.PortEnv+", else "+strconv.Itoa(ws.DefaultPort))
	flags.BoolVar(&f.debug, debugFlag, false, "run Reverb with debug output")
	flags.BoolVar(&f.noWatch, noWatchFlag, false, noWatchUsage)
}

func (f *wsFlags) run(cmd *cobra.Command, env *Env, extra []string) error {
	app, err := env.loadApp()
	if err != nil {
		return err
	}

	options, err := f.options(app)
	if err != nil {
		return usageError(cmd, err)
	}

	server, reason, err := ws.Detect(app.project, app.cfg.WS, options)

	switch {
	case errors.Is(err, ws.ErrNotFound):
		return &NotFoundError{Advice: Advice{}, Err: err}
	case errors.Is(err, ws.ErrNoDebug):
		return usageError(cmd, fmt.Errorf("--%s: %w", debugFlag, err))
	case err != nil:
		return fmt.Errorf("choose the websocket server: %w", err)
	}

	err = checkPortFree(options.Host, options.Port)
	if err != nil {
		return err
	}

	include := app.include
	if f.noWatch {
		include = nil
	}

	env.Output().Statusf("serving websockets with %s on ws://%s, %s (%s)", server.Name, options.Address(),
		changePhrase(serve.Restart), reason)

	return superviseCommand(cmd.Context(), env, supervisedCommand{
		name:     wsName,
		argv:     slices.Concat(server.Argv, extra),
		env:      server.Env,
		watch:    include,
		exclude:  app.cfg.Watch.Exclude,
		onChange: nil,
		grace:    defaultGrace,
	})
}

func (f *wsFlags) options(app loadedApp) (ws.Options, error) {
	port, err := ResolvePort(f.port, app.env, []string{serve.PortVar, ws.PortEnv}, ws.DefaultPort)
	if err != nil {
		return ws.Options{}, err
	}

	return ws.Options{
		PHP:   app.php,
		Host:  cmp.Or(f.host, app.env(ws.HostEnv), defaultHost),
		Port:  port,
		Debug: f.debug,
	}, nil
}
