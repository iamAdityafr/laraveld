package ws

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const (
	reverbLock = `{"packages": [{"name": "laravel/reverb", "version": "v1.4.0"}], "packages-dev": []}`
	plainLock  = `{"packages": [{"name": "laravel/framework", "version": "v12.0.0"}], "packages-dev": []}`
)

func project(t *testing.T, lock string) *laravel.Project {
	t.Helper()

	root := t.TempDir()
	testfs.Write(t, filepath.Join(root, "artisan"), "<?php\n")
	testfs.Write(t, filepath.Join(root, "composer.lock"), lock)

	return laravel.New(root, laravel.Options{EnvName: "", PHPBin: "", Cache: nil})
}

func TestDetect(t *testing.T) {
	t.Parallel()

	php := devconfig.Command{"php"}
	options := Options{PHP: php, Host: "0.0.0.0", Port: 6001, Debug: false}
	debug := options
	debug.Debug = true
	custom := devconfig.WS{Run: devconfig.Command{"/usr/bin/soketi", "start", "--host={host}", "--port={port}"}}

	cases := []struct {
		name       string
		lock       string
		cfg        devconfig.WS
		options    Options
		want       Server
		wantReason string
	}{
		{
			name:    "reverb installed",
			lock:    reverbLock,
			cfg:     devconfig.WS{Run: nil},
			options: options,
			want: Server{
				Name: reverb,
				Argv: []string{"php", "artisan", "reverb:start", "--host=0.0.0.0", "--port=6001"},
				Env:  nil,
			},
			wantReason: "laravel/reverb in composer.lock",
		},
		{
			name:    "reverb with debug",
			lock:    reverbLock,
			cfg:     devconfig.WS{Run: nil},
			options: debug,
			want: Server{
				Name: reverb,
				Argv: []string{"php", "artisan", "reverb:start", "--host=0.0.0.0", "--port=6001", "--debug"},
				Env:  nil,
			},
			wantReason: "laravel/reverb in composer.lock",
		},
		{
			name:    "custom command wins over reverb",
			lock:    reverbLock,
			cfg:     custom,
			options: options,
			want: Server{
				Name: "soketi",
				Argv: []string{"/usr/bin/soketi", "start", "--host=0.0.0.0", "--port=6001"},
				Env:  []string{serve.PortVar + "=6001"},
			},
			wantReason: "ws.run in laraveld.json",
		},
	}

	for _, c := range cases {
		got, reason, err := Detect(project(t, c.lock), c.cfg, c.options)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)

			continue
		}

		if got.Name != c.want.Name || !slices.Equal(got.Argv, c.want.Argv) || !slices.Equal(got.Env, c.want.Env) {
			t.Errorf("%s: server %+v, want %+v", c.name, got, c.want)
		}

		if reason != c.wantReason {
			t.Errorf("%s: reason %q, want %q", c.name, reason, c.wantReason)
		}
	}
}

func TestDetectErrors(t *testing.T) {
	t.Parallel()

	custom := devconfig.WS{Run: devconfig.Command{"soketi", "start"}}
	debug := Options{PHP: devconfig.Command{"php"}, Host: "127.0.0.1", Port: DefaultPort, Debug: true}

	cases := []struct {
		name string
		lock string
		cfg  devconfig.WS
		want error
	}{
		{name: "reverb not installed", lock: plainLock, cfg: devconfig.WS{Run: nil}, want: ErrNotFound},
		{name: "debug with a custom command", lock: reverbLock, cfg: custom, want: ErrNoDebug},
	}

	for _, c := range cases {
		_, _, err := Detect(project(t, c.lock), c.cfg, debug)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: error %v, want %v", c.name, err, c.want)
		}
	}

	if ErrNotFound.Error() != "no websocket server found: install laravel/reverb or set ws.run" {
		t.Errorf("not-found message %q", ErrNotFound)
	}
}
