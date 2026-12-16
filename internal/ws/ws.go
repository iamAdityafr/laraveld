// Package ws runs a Laravel app's websocket server: it picks the server the
// app uses and builds its command.
package ws

import (
	"errors"
	"net"
	"path/filepath"
	"strconv"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/serve"
)

const (
	// HostEnv is the .env key Reverb listens on.
	HostEnv = "REVERB_SERVER_HOST"
	// PortEnv is the .env key of the port Reverb listens on; REVERB_PORT is
	// what clients are told to connect to.
	PortEnv = "REVERB_SERVER_PORT"
	// DefaultPort is the port when nothing sets one.
	DefaultPort = 8080

	reverb        = "reverb"
	reverbPackage = "laravel/" + reverb
	runKey        = "ws.run"
	debugFlag     = "--debug"
)

var (
	// ErrNotFound is an app with neither Laravel Reverb nor ws.run.
	ErrNotFound = errors.New("no websocket server found: install " + reverbPackage + " or set " + runKey)
	// ErrNoDebug is Options.Debug for a server other than Reverb.
	ErrNoDebug = errors.New("debug output applies only to " + reverbPackage + ", not to " + runKey)
)

// Options is how the server is asked to run.
type Options struct {
	PHP   devconfig.Command
	Host  string
	Port  int
	Debug bool
}

// Address is host:port as servers take it, with IPv6 hosts bracketed.
func (o Options) Address() string {
	return net.JoinHostPort(o.Host, strconv.Itoa(o.Port))
}

// Server is the websocket server command of an app.
type Server struct {
	// Name is how status lines name the server.
	Name string
	// Argv is the server command.
	Argv []string
	// Env is the environment the server gets on top of the caller's.
	Env []string
}

// Detect picks the server for the app: ws.run from cfg with {host} and {port}
// replaced and the port in serve.PortVar, else Reverb when laravel/reverb is
// in composer.lock. reason says what decided it.
func Detect(project *laravel.Project, cfg devconfig.WS, o Options) (Server, string, error) {
	if cfg.Run != nil {
		if o.Debug {
			return Server{}, "", ErrNoDebug
		}

		return Server{
			Name: filepath.Base(cfg.Run[0]),
			Argv: cfg.Run.Expand(o.Host, o.Port),
			Env:  serve.CommandEnv(o.Port),
		}, runKey + " in " + devconfig.FileName, nil
	}

	if !project.HasPackage(reverbPackage) {
		return Server{}, "", ErrNotFound
	}

	argv := laravel.ArtisanCommand(o.PHP, "reverb:start", "--host="+o.Host, "--port="+strconv.Itoa(o.Port))
	if o.Debug {
		argv = append(argv, debugFlag)
	}

	return Server{Name: reverb, Argv: argv, Env: nil}, reverbPackage + " in composer.lock", nil
}
