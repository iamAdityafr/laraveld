// Package serve runs a Laravel app's web server: it picks the server the app
// uses, builds its command, and decides what each kind of file change asks of
// it.
package serve

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"slices"
	"strconv"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/watch"
)

// Reaction is what a change asks of a running server. Its values are the
// reactions serve.on_change names.
type Reaction string

const (
	// Nothing leaves the server as it is: it picks the change up by itself.
	Nothing = Reaction(devconfig.OnChangeNone)
	// Reload reloads the server's workers in place.
	Reload = Reaction(devconfig.OnChangeReload)
	// Restart stops the server's process group and starts it again.
	Restart = Reaction(devconfig.OnChangeRestart)
)

// OctaneServer is the server Laravel Octane runs the app on.
type OctaneServer string

// The servers Octane supports.
const (
	Swoole     OctaneServer = "swoole"
	RoadRunner OctaneServer = "roadrunner"
	FrankenPHP OctaneServer = "frankenphp"
)

const (
	defaultPort     = 8000
	octanePackage   = "laravel/octane"
	octaneServerKey = "octane.server"
	octaneServerEnv = "OCTANE_SERVER"
	octanePortEnv   = "OCTANE_PORT"
	octaneDefault   = RoadRunner
	serverPortEnv   = "SERVER_PORT"
	frankenPHPBin   = "frankenphp"
	caddyfile       = "Caddyfile"
	publicDir       = "public"
	runKey          = "serve.run"
	reloadKey       = "serve.reload"
)

// PortVar is the environment variable that sets the port of any server, and
// that a custom server command gets its port in.
const PortVar = "PORT"

var (
	// ErrOctaneMissing is serve.server octane in an app without laravel/octane.
	ErrOctaneMissing = errors.New(octanePackage + " is not in composer.lock")
	// ErrUnknownOctaneServer is an octane.server that Octane does not support.
	ErrUnknownOctaneServer = errors.New("unknown Octane server")
	// ErrNoCommand is serve.server command without serve.run or serve.reload.
	ErrNoCommand = errors.New("serve.server is command but neither " + runKey + " nor " +
		reloadKey + " is set")
	// ErrUnknownServer is a serve.server value with no profile.
	ErrUnknownServer = errors.New("unknown server")
	// ErrNoReload is serve.on_change reload for a server that cannot reload.
	ErrNoReload = errors.New("the server has no reload")
	// ErrNoProcess is serve.on_change restart when serve manages no process.
	ErrNoProcess = errors.New("serve runs no server process to restart")
	// ErrUnknownOnChange is a serve.on_change value with no reaction.
	ErrUnknownOnChange = errors.New("unknown on_change")
)

// Options is how the server is asked to run.
type Options struct {
	PHP     devconfig.Command
	Host    string
	Port    int
	Workers int
}

// Address is host:port as servers take it, with IPv6 hosts bracketed.
func (o Options) Address() string {
	return net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
}

// Profile is one way of serving an app: the command, where its port comes
// from, and what each kind of change asks of it.
type Profile struct {
	// Name is how status lines name the server.
	Name string
	// Argv is the server command; nil when the server runs outside serve,
	// which then only runs Reload on change.
	Argv func(o Options) []string
	// Env is the environment the server gets on top of serve's own.
	Env func(o Options) []string
	// PortEnv are the environment keys consulted for the port, in order.
	PortEnv []string
	// DefaultPort is the port when nothing sets one.
	DefaultPort int
	// Workers reports whether Options.Workers applies.
	Workers bool
	// OnChange is the reaction to a batch of changes of the given kind.
	OnChange func(kind watch.Kind) Reaction
	// Reload is the command that reloads the running server; nil when the
	// server has no reload.
	Reload func(o Options) []string
}

// Octane serves the app with `php artisan octane:start` on server. Swoole
// and RoadRunner reload their workers on a code change with
// `php artisan octane:reload`; FrankenPHP restarts, since an in-process
// worker reload can hang behind a long streamed response. octane:start
// --workers and octane:reload --server exist since laravel/octane 1.0;
// FrankenPHP needs a laravel/octane 2 release.
func Octane(server OctaneServer) Profile {
	serverFlag := "--server=" + string(server)
	codeReaction := Reload

	if server == FrankenPHP {
		codeReaction = Restart
	}

	return Profile{
		Name: "octane (" + string(server) + ")",
		Argv: func(o Options) []string {
			return laravel.ArtisanCommand(o.PHP, "octane:start", serverFlag, "--host="+o.Host,
				"--port="+strconv.Itoa(o.Port), "--workers="+strconv.Itoa(o.Workers))
		},
		Env:         noEnv,
		PortEnv:     []string{octanePortEnv},
		DefaultPort: defaultPort,
		Workers:     true,
		OnChange:    codeOr(codeReaction, Restart),
		Reload:      func(o Options) []string { return laravel.ArtisanCommand(o.PHP, "octane:reload", serverFlag) },
	}
}

// FrankenPHPServer serves the app with `frankenphp php-server` in classic
// mode, where every request boots the app: a code change needs nothing, an
// env or dependency change a restart. Needs FrankenPHP 1.0 or later.
func FrankenPHPServer() Profile {
	return Profile{
		Name: frankenPHPBin,
		Argv: func(o Options) []string {
			return []string{frankenPHPBin, "php-server", "--listen", o.Address(), "--root", publicDir}
		},
		Env:         noEnv,
		PortEnv:     []string{serverPortEnv},
		DefaultPort: defaultPort,
		Workers:     false,
		OnChange:    codeOr(Nothing, Restart),
		Reload:      nil,
	}
}

// Artisan serves the app with `php artisan serve`, which boots the app on
// every request and restarts itself when .env changes.
func Artisan() Profile {
	return Profile{
		Name: string(devconfig.ServerArtisan),
		Argv: func(o Options) []string {
			return laravel.ArtisanCommand(o.PHP, "serve", "--host="+o.Host, "--port="+strconv.Itoa(o.Port))
		},
		Env:         noEnv,
		PortEnv:     []string{serverPortEnv},
		DefaultPort: defaultPort,
		Workers:     false,
		OnChange:    codeOr(Nothing, Nothing),
		Reload:      nil,
	}
}

// Command serves the app with run, a custom server command whose {host} and
// {port} are replaced and which gets its port in PortVar. Every change
// restarts it; reload, when set, is what serve.on_change reload runs instead
// for code changes.
func Command(run, reload devconfig.Command) Profile {
	return Profile{
		Name:        string(devconfig.ServerCommand),
		Argv:        func(o Options) []string { return run.Expand(o.Host, o.Port) },
		Env:         func(o Options) []string { return CommandEnv(o.Port) },
		PortEnv:     nil,
		DefaultPort: defaultPort,
		Workers:     false,
		OnChange:    codeOr(Restart, Restart),
		Reload:      fixedReload(reload),
	}
}

// CommandEnv is the environment a custom server command listening on port
// gets on top of the caller's.
func CommandEnv(port int) []string { return []string{PortVar + "=" + strconv.Itoa(port)} }

// ExternalReload is a server serve does not run, such as php-fpm behind nginx:
// serve only runs reload on every change.
func ExternalReload(reload devconfig.Command) Profile {
	return Profile{
		Name:        string(devconfig.ServerCommand),
		Argv:        nil,
		Env:         noEnv,
		PortEnv:     nil,
		DefaultPort: defaultPort,
		Workers:     false,
		OnChange:    codeOr(Reload, Reload),
		Reload:      fixedReload(reload),
	}
}

// Managed reports whether serve runs the server process itself.
func (p Profile) Managed() bool { return p.Argv != nil }

// WithOnChange returns p reacting to code changes as onChange says; env and
// dependency changes keep the profile's reaction. Auto keeps p as it is.
func (p Profile) WithOnChange(onChange devconfig.OnChange) (Profile, error) {
	var code Reaction

	switch onChange {
	case devconfig.OnChangeAuto:
		return p, nil
	case devconfig.OnChangeNone:
		code = Nothing
	case devconfig.OnChangeRestart:
		if !p.Managed() {
			return Profile{}, fmt.Errorf("on_change %s: %w", onChange, ErrNoProcess)
		}

		code = Restart
	case devconfig.OnChangeReload:
		if p.Reload == nil {
			return Profile{}, fmt.Errorf("on_change %s with %s: %w", onChange, p.Name, ErrNoReload)
		}

		code = Reload
	default:
		return Profile{}, fmt.Errorf("%w %q", ErrUnknownOnChange, onChange)
	}

	profileReaction := p.OnChange
	p.OnChange = func(kind watch.Kind) Reaction {
		if kind == watch.Code {
			return code
		}

		return profileReaction(kind)
	}

	return p, nil
}

// Detect picks the profile for the app from cfg.Server, and for auto from
// serve.run and serve.reload, composer.lock, config('octane.server') read
// statically, a Caddyfile in the app root and a frankenphp binary found by
// lookPath; it never boots PHP. reason says what decided it, empty when
// cfg.Server named the server and nothing else was read.
func Detect(
	project *laravel.Project, cfg devconfig.Serve, lookPath func(string) (string, error),
) (Profile, string, error) {
	switch cfg.Server {
	case devconfig.ServerAuto:
		return detectAuto(project, cfg, lookPath)
	case devconfig.ServerOctane:
		if !project.HasPackage(octanePackage) {
			return Profile{}, "", ErrOctaneMissing
		}

		return detectOctane(project)
	case devconfig.ServerFrankenPHP:
		return FrankenPHPServer(), "", nil
	case devconfig.ServerArtisan:
		return Artisan(), "", nil
	case devconfig.ServerCommand:
		profile, reason, ok := configured(cfg)
		if !ok {
			return Profile{}, "", ErrNoCommand
		}

		return profile, reason, nil
	default:
		return Profile{}, "", fmt.Errorf("%w %q", ErrUnknownServer, cfg.Server)
	}
}

func detectAuto(
	project *laravel.Project, cfg devconfig.Serve, lookPath func(string) (string, error),
) (Profile, string, error) {
	if profile, reason, ok := configured(cfg); ok {
		return profile, reason, nil
	}

	if project.HasPackage(octanePackage) {
		profile, reason, err := detectOctane(project)
		if err != nil {
			return Profile{}, "", err
		}

		return profile, octanePackage + " in composer.lock, " + reason, nil
	}

	const noOctane = "no " + octanePackage + " in composer.lock"

	_, err := os.Stat(project.Path(caddyfile))
	if err == nil {
		return FrankenPHPServer(), caddyfile + " in the app root, " + noOctane, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return Profile{}, "", fmt.Errorf("detect the server: %w", err)
	}

	path, err := lookPath(frankenPHPBin)
	if err == nil {
		return FrankenPHPServer(), frankenPHPBin + " at " + path + ", " + noOctane, nil
	}

	return Artisan(), noOctane + ", no " + caddyfile + " or " + frankenPHPBin + " binary", nil
}

func configured(cfg devconfig.Serve) (Profile, string, bool) {
	inFile := " in " + devconfig.FileName

	switch {
	case cfg.Run != nil:
		return Command(cfg.Run, cfg.Reload), runKey + inFile, true
	case cfg.Reload != nil:
		return ExternalReload(cfg.Reload), reloadKey + inFile + " without " + runKey, true
	default:
		return Profile{}, "", false
	}
}

func detectOctane(project *laravel.Project) (Profile, string, error) {
	server, reason, err := octaneServer(project)
	if err != nil {
		return Profile{}, "", err
	}

	return Octane(server), reason, nil
}

func octaneServer(project *laravel.Project) (OctaneServer, string, error) {
	value, err := project.Config(octaneServerKey)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", fmt.Errorf("read config('%s'): %w", octaneServerKey, err)
	}

	envValue := project.Env(octaneServerEnv, "")
	name, fromConfig := value.Value.(string)

	var reason string

	switch {
	case fromConfig && name != "" && name != envValue:
		reason = octaneServerKey + "=" + name
	case envValue != "":
		name, reason = envValue, octaneServerEnv+"="+envValue
	default:
		name, reason = string(octaneDefault), "Octane's default server "+string(octaneDefault)
	}

	server := OctaneServer(name)
	if !slices.Contains([]OctaneServer{Swoole, RoadRunner, FrankenPHP}, server) {
		return "", "", fmt.Errorf("%s: %w %q", reason, ErrUnknownOctaneServer, name)
	}

	return server, reason, nil
}

func codeOr(code, other Reaction) func(watch.Kind) Reaction {
	return func(kind watch.Kind) Reaction {
		if kind == watch.Code {
			return code
		}

		return other
	}
}

func fixedReload(reload devconfig.Command) func(Options) []string {
	if reload == nil {
		return nil
	}

	return func(Options) []string { return reload }
}

func noEnv(Options) []string { return nil }
