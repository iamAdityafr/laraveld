package serve

import (
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	octaneLock    = `{"packages": [{"name": "laravel/octane", "version": "v2.6.0"}], "packages-dev": []}`
	plainLock     = `{"packages": [{"name": "laravel/framework", "version": "v12.0.0"}], "packages-dev": []}`
	octaneConfig  = "<?php\n\nreturn ['server' => env('OCTANE_SERVER', 'roadrunner')];\n"
	pinnedConfig  = "<?php\n\nreturn ['server' => 'swoole'];\n"
	frankenPHPAt  = "/usr/bin/frankenphp"
	noOctane      = "no laravel/octane in composer.lock"
	octaneInLock  = "laravel/octane in composer.lock, "
	runFromConfig = "serve.run in laraveld.json"
)

type app struct {
	lock     string
	config   string
	env      string
	caddy    bool
	onPath   bool
	settings devconfig.Serve
}

func (a app) project(t *testing.T) *laravel.Project {
	t.Helper()

	root := t.TempDir()
	testfs.Write(t, filepath.Join(root, "artisan"), "<?php\n")
	testfs.Write(t, filepath.Join(root, "composer.lock"), a.lock)

	if a.config != "" {
		testfs.Mkdir(t, filepath.Join(root, "config"))
		testfs.Write(t, filepath.Join(root, "config", "octane.php"), a.config)
	}

	if a.env != "" {
		testfs.Write(t, filepath.Join(root, laravel.DotEnv), a.env+"\n")
	}

	if a.caddy {
		testfs.Write(t, filepath.Join(root, caddyfile), "localhost\n")
	}

	return laravel.New(root, laravel.Options{EnvName: "", PHPBin: "", Cache: nil})
}

func (a app) lookPath(file string) (string, error) {
	if a.onPath && file == frankenPHPBin {
		return frankenPHPAt, nil
	}

	return "", exec.ErrNotFound
}

func settings(server devconfig.Server, run, reload devconfig.Command) devconfig.Serve {
	cfg := devconfig.Defaults().Serve
	cfg.Server = server
	cfg.Run = run
	cfg.Reload = reload

	return cfg
}

func TestDetect(t *testing.T) {
	t.Parallel()

	auto := settings(devconfig.ServerAuto, nil, nil)
	run := devconfig.Command{"php", "-S", "{host}:{port}"}
	reload := devconfig.Command{"sudo", "systemctl", "reload", "php-fpm"}

	cases := []struct {
		name    string
		app     app
		profile string
		managed bool
		reason  string
		err     error
	}{
		{
			name:    "plain app",
			app:     app{lock: plainLock, config: "", env: "", caddy: false, onPath: false, settings: auto},
			profile: "artisan", managed: true, reason: noOctane + ", no Caddyfile or frankenphp binary", err: nil,
		},
		{
			name:    "caddyfile",
			app:     app{lock: plainLock, config: "", env: "", caddy: true, onPath: false, settings: auto},
			profile: "frankenphp", managed: true, reason: "Caddyfile in the app root, " + noOctane, err: nil,
		},
		{
			name:    "frankenphp on PATH",
			app:     app{lock: plainLock, config: "", env: "", caddy: false, onPath: true, settings: auto},
			profile: "frankenphp", managed: true, reason: "frankenphp at " + frankenPHPAt + ", " + noOctane, err: nil,
		},
		{
			name:    "octane on swoole from .env",
			app:     app{lock: octaneLock, config: octaneConfig, env: "OCTANE_SERVER=swoole", caddy: true, onPath: true, settings: auto},
			profile: "octane (swoole)", managed: true, reason: octaneInLock + "OCTANE_SERVER=swoole", err: nil,
		},
		{
			name:    "octane on frankenphp from .env",
			app:     app{lock: octaneLock, config: octaneConfig, env: "OCTANE_SERVER=frankenphp", caddy: false, onPath: false, settings: auto},
			profile: "octane (frankenphp)", managed: true, reason: octaneInLock + "OCTANE_SERVER=frankenphp", err: nil,
		},
		{
			name:    "octane on the config default",
			app:     app{lock: octaneLock, config: octaneConfig, env: "", caddy: false, onPath: false, settings: auto},
			profile: "octane (roadrunner)", managed: true, reason: octaneInLock + "octane.server=roadrunner", err: nil,
		},
		{
			name:    "octane config pinned over .env",
			app:     app{lock: octaneLock, config: pinnedConfig, env: "OCTANE_SERVER=frankenphp", caddy: false, onPath: false, settings: auto},
			profile: "octane (swoole)", managed: true, reason: octaneInLock + "octane.server=swoole", err: nil,
		},
		{
			name:    "octane without published config",
			app:     app{lock: octaneLock, config: "", env: "", caddy: false, onPath: false, settings: auto},
			profile: "octane (roadrunner)", managed: true, reason: octaneInLock + "Octane's default server roadrunner", err: nil,
		},
		{
			name:    "octane on an unknown server",
			app:     app{lock: octaneLock, config: octaneConfig, env: "OCTANE_SERVER=nginx", caddy: false, onPath: false, settings: auto},
			profile: "", managed: false, reason: "", err: ErrUnknownOctaneServer,
		},
		{
			name: "config names artisan in an octane app",
			app: app{
				lock: octaneLock, config: octaneConfig, env: "OCTANE_SERVER=swoole", caddy: false, onPath: false,
				settings: settings(devconfig.ServerArtisan, nil, nil),
			},
			profile: "artisan", managed: true, reason: "", err: nil,
		},
		{
			name: "config names octane without octane",
			app: app{
				lock: plainLock, config: "", env: "", caddy: false, onPath: false,
				settings: settings(devconfig.ServerOctane, nil, nil),
			},
			profile: "", managed: false, reason: "", err: ErrOctaneMissing,
		},
		{
			name: "serve.run beats octane",
			app: app{
				lock: octaneLock, config: octaneConfig, env: "", caddy: false, onPath: false,
				settings: settings(devconfig.ServerAuto, run, nil),
			},
			profile: "command", managed: true, reason: runFromConfig, err: nil,
		},
		{
			name: "serve.reload without serve.run",
			app: app{
				lock: plainLock, config: "", env: "", caddy: false, onPath: false,
				settings: settings(devconfig.ServerCommand, nil, reload),
			},
			profile: "command", managed: false, reason: "serve.reload in laraveld.json without serve.run", err: nil,
		},
		{
			name: "command without a command",
			app: app{
				lock: plainLock, config: "", env: "", caddy: false, onPath: false,
				settings: settings(devconfig.ServerCommand, nil, nil),
			},
			profile: "", managed: false, reason: "", err: ErrNoCommand,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			profile, reason, err := Detect(tc.app.project(t), tc.app.settings, tc.app.lookPath)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}

			if profile.Name != tc.profile || profile.Managed() != tc.managed || reason != tc.reason {
				t.Fatalf("Detect = %q managed=%v (%q), want %q managed=%v (%q)",
					profile.Name, profile.Managed(), reason, tc.profile, tc.managed, tc.reason)
			}
		})
	}
}

func TestArgv(t *testing.T) {
	t.Parallel()

	local := Options{PHP: devconfig.Command{"php"}, Host: "127.0.0.1", Port: 8000, Workers: 2}
	cli := Options{PHP: devconfig.Command{"frankenphp", "php-cli"}, Host: "::1", Port: 9000, Workers: 4}
	custom := Command(devconfig.Command{"php", "-S", "{host}:{port}", "-t", "public"}, nil)

	cases := []struct {
		name    string
		profile Profile
		options Options
		argv    []string
		env     []string
		reload  []string
	}{
		{
			name: "octane swoole", profile: Octane(Swoole), options: local,
			argv: []string{
				"php", "artisan", "octane:start", "--server=swoole", "--host=127.0.0.1", "--port=8000", "--workers=2",
			},
			env:    nil,
			reload: []string{"php", "artisan", "octane:reload", "--server=swoole"},
		},
		{
			name: "octane frankenphp through php-cli", profile: Octane(FrankenPHP), options: cli,
			argv: []string{
				"frankenphp", "php-cli", "artisan", "octane:start", "--server=frankenphp", "--host=::1",
				"--port=9000", "--workers=4",
			},
			env:    nil,
			reload: []string{"frankenphp", "php-cli", "artisan", "octane:reload", "--server=frankenphp"},
		},
		{
			name: "frankenphp", profile: FrankenPHPServer(), options: cli,
			argv:   []string{"frankenphp", "php-server", "--listen", "[::1]:9000", "--root", "public"},
			env:    nil,
			reload: nil,
		},
		{
			name: "artisan", profile: Artisan(), options: local,
			argv:   []string{"php", "artisan", "serve", "--host=127.0.0.1", "--port=8000"},
			env:    nil,
			reload: nil,
		},
		{
			name: "command", profile: custom, options: local,
			argv:   []string{"php", "-S", "127.0.0.1:8000", "-t", "public"},
			env:    []string{"PORT=8000"},
			reload: nil,
		},
	}

	for _, tc := range cases {
		if got := tc.profile.Argv(tc.options); !slices.Equal(got, tc.argv) {
			t.Errorf("%s: Argv = %q, want %q", tc.name, got, tc.argv)
		}

		if got := tc.profile.Env(tc.options); !slices.Equal(got, tc.env) {
			t.Errorf("%s: Env = %q, want %q", tc.name, got, tc.env)
		}

		if (tc.profile.Reload == nil) != (tc.reload == nil) {
			t.Errorf("%s: has reload = %v, want %v", tc.name, tc.profile.Reload != nil, tc.reload != nil)

			continue
		}

		if tc.reload != nil && !slices.Equal(tc.profile.Reload(tc.options), tc.reload) {
			t.Errorf("%s: Reload = %q, want %q", tc.name, tc.profile.Reload(tc.options), tc.reload)
		}
	}
}

func TestReactions(t *testing.T) {
	t.Parallel()

	reload := devconfig.Command{"kill", "-USR2", "1"}
	cases := []struct {
		name     string
		profile  Profile
		onChange devconfig.OnChange
		want     [3]Reaction
	}{
		{"octane swoole", Octane(Swoole), devconfig.OnChangeAuto, [3]Reaction{Reload, Restart, Restart}},
		{"octane roadrunner", Octane(RoadRunner), devconfig.OnChangeAuto, [3]Reaction{Reload, Restart, Restart}},
		{"octane frankenphp", Octane(FrankenPHP), devconfig.OnChangeAuto, [3]Reaction{Restart, Restart, Restart}},
		{"octane frankenphp reload", Octane(FrankenPHP), devconfig.OnChangeReload, [3]Reaction{Reload, Restart, Restart}},
		{"octane swoole restart", Octane(Swoole), devconfig.OnChangeRestart, [3]Reaction{Restart, Restart, Restart}},
		{"octane swoole none", Octane(Swoole), devconfig.OnChangeNone, [3]Reaction{Nothing, Restart, Restart}},
		{"frankenphp", FrankenPHPServer(), devconfig.OnChangeAuto, [3]Reaction{Nothing, Restart, Restart}},
		{"frankenphp restart", FrankenPHPServer(), devconfig.OnChangeRestart, [3]Reaction{Restart, Restart, Restart}},
		{"artisan", Artisan(), devconfig.OnChangeAuto, [3]Reaction{Nothing, Nothing, Nothing}},
		{"artisan restart", Artisan(), devconfig.OnChangeRestart, [3]Reaction{Restart, Nothing, Nothing}},
		{"command", Command(reload, nil), devconfig.OnChangeAuto, [3]Reaction{Restart, Restart, Restart}},
		{"command none", Command(reload, nil), devconfig.OnChangeNone, [3]Reaction{Nothing, Restart, Restart}},
		{"command reload", Command(reload, reload), devconfig.OnChangeReload, [3]Reaction{Reload, Restart, Restart}},
		{"external", ExternalReload(reload), devconfig.OnChangeAuto, [3]Reaction{Reload, Reload, Reload}},
		{"external none", ExternalReload(reload), devconfig.OnChangeNone, [3]Reaction{Nothing, Reload, Reload}},
	}

	for _, tc := range cases {
		profile, err := tc.profile.WithOnChange(tc.onChange)
		if err != nil {
			t.Errorf("%s: WithOnChange(%s): %v", tc.name, tc.onChange, err)

			continue
		}

		for i, kind := range []watch.Kind{watch.Code, watch.Env, watch.Dependencies} {
			if got := profile.OnChange(kind); got != tc.want[i] {
				t.Errorf("%s: kind %d reacts %s, want %s", tc.name, kind, got, tc.want[i])
			}
		}
	}
}

func TestWithOnChangeRejects(t *testing.T) {
	t.Parallel()

	cases := []struct {
		profile  Profile
		onChange devconfig.OnChange
		err      error
	}{
		{Artisan(), devconfig.OnChangeReload, ErrNoReload},
		{FrankenPHPServer(), devconfig.OnChangeReload, ErrNoReload},
		{Command(devconfig.Command{"true"}, nil), devconfig.OnChangeReload, ErrNoReload},
		{ExternalReload(devconfig.Command{"true"}), devconfig.OnChangeRestart, ErrNoProcess},
		{Artisan(), devconfig.OnChange("sometimes"), ErrUnknownOnChange},
	}

	for _, tc := range cases {
		_, err := tc.profile.WithOnChange(tc.onChange)
		if !errors.Is(err, tc.err) {
			t.Errorf("%s with on_change %s: err = %v, want %v", tc.profile.Name, tc.onChange, err, tc.err)
		}
	}
}
