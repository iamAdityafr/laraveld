package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/runtime"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/stack"
	"github.com/stubbedev/laraveld/internal/ws"
)

const (
	wsName    = stack.WSName
	debugFlag = "debug"
	wsScheme  = "ws://"
)

type wsFlags struct {
	host    string
	port    int
	debug   bool
	noWatch bool
}

type wsRequest struct {
	host  string
	port  int
	debug bool
	extra []string
}

type wsPlan struct {
	server  ws.Server
	reason  string
	options ws.Options
	command supervisedCommand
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

	plan, err := planWS(env, app, wsRequest{host: f.host, port: f.port, debug: f.debug, extra: extra})
	if err != nil {
		return err
	}

	watching := app.watching()
	if f.noWatch {
		watching = watchSet{include: nil, exclude: nil}
	}

	return runPart(cmd.Context(), env, partRun{root: app.root, command: wsName, watching: watching, part: plan.part()})
}

func configuredWS() wsRequest {
	return wsRequest{host: "", port: 0, debug: false, extra: nil}
}

func planWS(env *Env, app loadedApp, req wsRequest) (wsPlan, error) {
	options, err := req.options(app)
	if err != nil {
		return wsPlan{}, invalid(err)
	}

	server, reason, err := ws.Detect(app.project, app.cfg.WS, options)

	switch {
	case errors.Is(err, ws.ErrNotFound):
		return wsPlan{}, &NotFoundError{Advice: Advice{}, Err: err}
	case errors.Is(err, ws.ErrNoDebug):
		return wsPlan{}, invalid(fmt.Errorf("--%s: %w", debugFlag, err))
	case err != nil:
		return wsPlan{}, fmt.Errorf("choose the websocket server: %w", err)
	}

	return wsPlan{
		server:  server,
		reason:  reason,
		options: options,
		command: supervisedCommand{
			name:     wsName,
			spec:     childSpec(env, app.root, slices.Concat(server.Argv, req.extra), server.Env),
			groups:   env.process.groups,
			onChange: nil,
			grace:    defaultGrace,
		},
	}, nil
}

func (r wsRequest) options(app loadedApp) (ws.Options, error) {
	port, err := ResolvePort(r.port, app.env, []string{serve.PortVar, ws.PortEnv}, ws.DefaultPort)
	if err != nil {
		return ws.Options{}, err
	}

	return ws.Options{
		PHP:   app.php,
		Host:  cmp.Or(r.host, app.env(ws.HostEnv), defaultHost),
		Port:  port,
		Debug: r.debug,
	}, nil
}

func (p wsPlan) part() plannedPart {
	return plannedPart{
		parts: []runtime.Part{{
			Name:    wsName,
			State:   runtime.PhaseStarting,
			Host:    p.options.Host,
			Port:    p.options.Port,
			URL:     wsScheme + p.options.Address(),
			Profile: p.server.Name,
		}},
		run: func(ctx context.Context, outputs partOutputs, feed stack.Feed) error {
			return p.run(ctx, outputs(wsName), feed)
		},
	}
}

func (p wsPlan) run(ctx context.Context, out Output, feed stack.Feed) error {
	out.Statusf("serving websockets with %s on %s%s, %s (%s)", p.server.Name, wsScheme, p.options.Address(),
		changePhrase(serve.Restart), p.reason)

	return p.command.run(ctx, out, feed)
}
