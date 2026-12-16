package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	serveName    = "serve"
	serverFlag   = "server"
	hostFlag     = "host"
	portFlag     = "port"
	workersFlag  = "workers"
	onChangeFlag = "on-change"
	phpEnv       = "LARAVELD_PHP"
	enumSep      = "|"
)

var (
	errExtraBeforeDash = errors.New("extra server arguments go after --")
	errTooFewWorkers   = errors.New("workers must be at least 1")
	errNotApplicable   = errors.New("does not apply")
	errInvalidValue    = errors.New("invalid value")

	servers = []devconfig.Server{
		devconfig.ServerAuto, devconfig.ServerOctane, devconfig.ServerArtisan,
		devconfig.ServerFrankenPHP, devconfig.ServerCommand,
	}
	onChanges = []devconfig.OnChange{
		devconfig.OnChangeAuto, devconfig.OnChangeRestart, devconfig.OnChangeReload, devconfig.OnChangeNone,
	}
	externalServerFlags = []string{hostFlag, portFlag, workersFlag, noWatchFlag}
)

type serveFlags struct {
	server   devconfig.Server
	host     string
	port     int
	workers  int
	onChange devconfig.OnChange
	noWatch  bool
}

type serveRun struct {
	cmd     *cobra.Command
	env     *Env
	root    string
	profile serve.Profile
	reason  string
	options serve.Options
	include []string
	exclude []string
}

func newServeCmd(env *Env) *cobra.Command {
	var flags serveFlags

	cmd := new(cobra.Command)
	cmd.Use = serveName + " [flags] [-- extra server args...]"
	cmd.Short = "Run the app's web server and reload or restart it on change"
	cmd.Long = "Run the app's web server as its own process group and react to file changes the way the server " +
		"needs: a worker reload for Octane on Swoole or RoadRunner, a restart for Octane on FrankenPHP and on " +
		".env or composer.lock changes, nothing where every request boots the app.\n\n" +
		"--" + serverFlag + " auto picks serve.run from " + devconfig.FileName + ", Octane when laravel/octane is " +
		"installed, FrankenPHP when the app has a Caddyfile or frankenphp is on PATH, else php artisan serve.\n" +
		"The port is --" + portFlag + ", else $" + serve.PortVar + ", else the server's .env key " +
		"(such as OCTANE_PORT), else the server's default. " + phpEnv + " overrides the PHP command.\n" +
		"With serve.reload and no serve.run, serve runs no server and only runs serve.reload on change."
	cmd.Example = "  " + programName + " serve\n" +
		"  " + programName + " serve --" + portFlag + " 8080 --" + workersFlag + " 4\n" +
		"  " + programName + " serve --" + serverFlag + " octane --" + onChangeFlag + " reload\n" +
		"  " + programName + " serve -- --log-level=debug"
	cmd.Args = extraServerArgs
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return flags.run(cmd, env, args) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *serveFlags) register(flags *pflag.FlagSet) {
	defaults := devconfig.Defaults().Serve
	f.server = defaults.Server
	f.onChange = defaults.OnChange

	flags.Var(&enumFlag[devconfig.Server]{value: &f.server, allowed: servers}, serverFlag,
		"the server to run; when unset, serve.server from "+devconfig.FileName)
	flags.StringVar(&f.host, hostFlag, defaultHost, "the address to listen on")
	flags.IntVar(&f.port, portFlag, 0, "the port to listen on; when unset, $"+serve.PortVar+", the server's .env key, else its default")
	flags.IntVar(&f.workers, workersFlag, defaults.Workers,
		"workers of an Octane server; when unset, serve.workers from "+devconfig.FileName)
	flags.Var(&enumFlag[devconfig.OnChange]{value: &f.onChange, allowed: onChanges}, onChangeFlag,
		"the reaction to a code change; when unset, serve.on_change from "+devconfig.FileName)
	flags.BoolVar(&f.noWatch, noWatchFlag, false, noWatchUsage)
}

func extraServerArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 && cmd.ArgsLenAtDash() != 0 {
		return usageError(cmd, errExtraBeforeDash)
	}

	return nil
}

func (f *serveFlags) run(cmd *cobra.Command, env *Env, extra []string) error {
	run, err := f.resolve(cmd, env)
	if err != nil {
		return err
	}

	if !run.profile.Managed() {
		return run.reloadOnChange(cmd.Flags(), extra)
	}

	return run.serve(cmd.Flags(), extra)
}

func (f *serveFlags) resolve(cmd *cobra.Command, env *Env) (serveRun, error) {
	root, err := env.Root()
	if err != nil {
		return serveRun{}, err
	}

	cfg, _, err := devconfig.Load(root, env.EnvName())
	if err != nil {
		return serveRun{}, fmt.Errorf("load %s: %w", devconfig.FileName, err)
	}

	settings := f.settings(cmd.Flags(), cfg.Serve)
	if settings.Workers < 1 {
		return serveRun{}, usageError(cmd, fmt.Errorf("%w, got %d", errTooFewWorkers, settings.Workers))
	}

	php, err := phpCommand(env.process.getenv, cfg.PHP)
	if err != nil {
		return serveRun{}, err
	}

	project := laravel.New(root, laravel.Options{EnvName: env.EnvName(), PHPBin: "", Cache: nil})

	profile, reason, err := serve.Detect(project, settings, exec.LookPath)
	if err != nil {
		return serveRun{}, fmt.Errorf("choose the server: %w", err)
	}

	profile, err = profile.WithOnChange(settings.OnChange)
	if err != nil {
		return serveRun{}, usageError(cmd, err)
	}

	port := 0
	if profile.Managed() {
		port, err = ResolvePort(f.port, appEnv(env.process.getenv, project),
			slices.Concat([]string{serve.PortVar}, profile.PortEnv), profile.DefaultPort)
		if err != nil {
			return serveRun{}, usageError(cmd, err)
		}
	}

	include := withEnvOverlay(cfg.Watch.Include, env.EnvName())
	if f.noWatch {
		include = nil
	}

	return serveRun{
		cmd:     cmd,
		env:     env,
		root:    root,
		profile: profile,
		reason:  joinNonEmpty(serverSource(cmd.Flags(), settings.Server), reason),
		options: serve.Options{PHP: php, Host: f.host, Port: port, Workers: settings.Workers},
		include: include,
		exclude: cfg.Watch.Exclude,
	}, nil
}

func (f *serveFlags) settings(flags *pflag.FlagSet, file devconfig.Serve) devconfig.Serve {
	if flags.Changed(serverFlag) {
		file.Server = f.server
	}

	if flags.Changed(onChangeFlag) {
		file.OnChange = f.onChange
	}

	if flags.Changed(workersFlag) {
		file.Workers = f.workers
	}

	return file
}

func serverSource(flags *pflag.FlagSet, server devconfig.Server) string {
	switch {
	case flags.Changed(serverFlag):
		return "--" + serverFlag + " " + string(server)
	case server != devconfig.ServerAuto:
		return "serve.server in " + devconfig.FileName
	default:
		return ""
	}
}

func phpCommand(getenv func(string) string, configured devconfig.Command) (devconfig.Command, error) {
	value := getenv(phpEnv)
	if value == "" {
		return configured, nil
	}

	php, err := devconfig.ParseCommand(value)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", phpEnv, err)
	}

	return php, nil
}

func (r serveRun) serve(flags *pflag.FlagSet, extra []string) error {
	if flags.Changed(workersFlag) && !r.profile.Workers {
		return usageError(r.cmd, fmt.Errorf("--%s %w to %s", workersFlag, errNotApplicable, r.profile.Name))
	}

	err := checkPortFree(r.options.Host, r.options.Port)
	if err != nil {
		return err
	}

	workers := ""
	if r.profile.Workers {
		workers = ", " + strconv.Itoa(r.options.Workers) + " workers"
	}

	out := r.env.Output()
	out.Statusf("serving with %s on http://%s%s, %s (%s)", r.profile.Name, r.options.Address(), workers,
		changePhrase(r.profile.OnChange(watch.Code)), r.reason)

	return superviseCommand(r.cmd.Context(), r.env, supervisedCommand{
		name:    serveName,
		argv:    slices.Concat(r.profile.Argv(r.options), extra),
		env:     r.profile.Env(r.options),
		watch:   r.include,
		exclude: r.exclude,
		onChange: serve.OnChange(r.profile.OnChange, r.reloader(func(err error) {
			out.Statusf("%s: reload failed, restarting instead: %v", serveName, err)
		})),
		grace: defaultGrace,
	})
}

func (r serveRun) reloadOnChange(flags *pflag.FlagSet, extra []string) error {
	for _, name := range externalServerFlags {
		if flags.Changed(name) {
			return usageError(r.cmd, fmt.Errorf("--%s %w without serve.run", name, errNotApplicable))
		}
	}

	if len(extra) > 0 {
		return usageError(r.cmd, fmt.Errorf("extra server arguments %w without serve.run", errNotApplicable))
	}

	ctx, cancel := context.WithCancel(r.cmd.Context())
	defer cancel()

	changes, err := watchChanges(ctx, r.root, r.include, r.exclude)
	if err != nil {
		return err
	}

	out := r.env.Output()
	out.Statusf("watching for changes, %s with %s (%s)", changePhrase(r.profile.OnChange(watch.Code)),
		strings.Join(r.profile.Reload(r.options), " "), r.reason)

	return serve.WatchReload(ctx, changes, r.profile.OnChange, r.reloader(func(err error) {
		out.Statusf("%s: reload failed: %v", serveName, err)
	}))
}

func (r serveRun) reloader(failed func(error)) serve.Reloader {
	var argv []string
	if r.profile.Reload != nil {
		argv = r.profile.Reload(r.options)
	}

	out := r.env.Output()
	spec := childSpec(r.env, r.root, nil, r.profile.Env(r.options))
	spec.Stderr = out.ChildStderr()

	return serve.Reloader{
		Argv: argv,
		Run:  serve.GroupRunner(spec, defaultGrace),
		Report: func(paths []string, err error) {
			if err != nil {
				failed(err)

				return
			}

			out.Statusf("%s: reloaded changed=%d", serveName, len(paths))
		},
	}
}

func changePhrase(reaction serve.Reaction) string {
	switch reaction {
	case serve.Nothing:
		return "nothing to reload on change"
	case serve.Reload:
		return "reload on change"
	case serve.Restart:
		return "restart on change"
	}

	return string(reaction) + " on change"
}

func joinNonEmpty(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), ", ")
}

type enumFlag[T ~string] struct {
	value   *T
	allowed []T
}

func (f *enumFlag[T]) String() string { return string(*f.value) }

func (f *enumFlag[T]) Type() string {
	names := make([]string, len(f.allowed))
	for i, value := range f.allowed {
		names[i] = string(value)
	}

	return strings.Join(names, enumSep)
}

func (f *enumFlag[T]) Set(value string) error {
	if !slices.Contains(f.allowed, T(value)) {
		return fmt.Errorf("%w %q, want one of %s", errInvalidValue, value, f.Type())
	}

	*f.value = T(value)

	return nil
}
