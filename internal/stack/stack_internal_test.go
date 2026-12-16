package stack

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const (
	octaneLock    = `{"packages": [{"name": "laravel/octane", "version": "v2.6.0"}], "packages-dev": []}`
	reverbLock    = `{"packages": [{"name": "laravel/reverb", "version": "v1.4.0"}], "packages-dev": []}`
	redisQueue    = `<?php return ['default' => 'redis', 'connections' => ['redis' => ['driver' => 'redis']]];`
	syncQueue     = `<?php return ['default' => 'sync', 'connections' => ['sync' => ['driver' => 'sync']]];`
	devPackage    = `{"scripts": {"dev": "vite", "build": "vite build"}}`
	buildPackage  = `{"scripts": {"build": "vite build"}}`
	testPartsList = "serve, queue:bulk, queue:mail, ws, horizon, vite"
)

type appFiles map[string]string

func project(t *testing.T, files appFiles) *laravel.Project {
	t.Helper()

	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		testfs.Mkdir(t, filepath.Dir(path))
		testfs.Write(t, path, content)
	}

	return laravel.New(root, laravel.Options{EnvName: "", PHPBin: "", Cache: nil})
}

func withGroups(names ...string) devconfig.Config {
	cfg := devconfig.Defaults()
	cfg.Queue.Groups = map[string]devconfig.Group{}

	for _, name := range names {
		cfg.Queue.Groups[name] = devconfig.DefaultGroup()
	}

	return cfg
}

func withProcess(cfg devconfig.Config, name string, run ...string) devconfig.Config {
	cfg.Processes = map[string]devconfig.Process{name: {Run: run, Watch: true, Cwd: "", Env: nil}}

	return cfg
}

func TestPlan(t *testing.T) {
	t.Parallel()

	full := appFiles{
		"composer.lock": reverbLock, "config/queue.php": redisQueue, "package.json": devPackage, "yarn.lock": "",
	}
	fullConfig := withProcess(withGroups("mail", "bulk"), "horizon", "php", "artisan", "horizon")

	cases := []struct {
		name   string
		files  appFiles
		cfg    devconfig.Config
		only   []string
		except []string
		want   []string
	}{
		{name: "bare app", files: appFiles{}, cfg: devconfig.Defaults(), want: []string{"serve"}},
		{name: "octane", files: appFiles{"composer.lock": octaneLock}, cfg: devconfig.Defaults(), want: []string{"serve"}},
		{name: "reverb", files: appFiles{"composer.lock": reverbLock}, cfg: devconfig.Defaults(), want: []string{"serve", "ws"}},
		{
			name: "ws.run without reverb", files: appFiles{},
			cfg:  func() devconfig.Config { c := devconfig.Defaults(); c.WS.Run = []string{"soketi"}; return c }(),
			want: []string{"serve", "ws"},
		},
		{
			name: "redis queue without groups", files: appFiles{"config/queue.php": redisQueue},
			cfg: devconfig.Defaults(), want: []string{"serve", "queue:default"},
		},
		{
			name: "sync queue", files: appFiles{"config/queue.php": syncQueue},
			cfg: withGroups("mail"), want: []string{"serve"},
		},
		{
			name: "dev script", files: appFiles{"package.json": devPackage},
			cfg: devconfig.Defaults(), want: []string{"serve", "vite"},
		},
		{
			name: "no dev script", files: appFiles{"package.json": buildPackage},
			cfg: devconfig.Defaults(), want: []string{"serve"},
		},
		{
			name: "processes.vite replaces the dev script", files: appFiles{"package.json": devPackage},
			cfg: withProcess(devconfig.Defaults(), "vite", "node", "dev.js"), want: []string{"serve", "vite"},
		},
		{name: "everything", files: full, cfg: fullConfig, want: []string{
			"serve", "queue:bulk", "queue:mail", "ws", "horizon", "vite",
		}},
		{name: "only queue", files: full, cfg: fullConfig, only: []string{"queue"}, want: []string{
			"queue:bulk", "queue:mail",
		}},
		{name: "only one group", files: full, cfg: fullConfig, only: []string{"queue:mail", "ws"}, want: []string{
			"queue:mail", "ws",
		}},
		{name: "except", files: full, cfg: fullConfig, except: []string{"vite", "queue:bulk"}, want: []string{
			"serve", "queue:mail", "ws", "horizon",
		}},
		{name: "only and except", files: full, cfg: fullConfig, only: []string{"queue", "serve"},
			except: []string{"queue:bulk"}, want: []string{"serve", "queue:mail"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parts, err := Plan(project(t, tc.files), tc.cfg, tc.only, tc.except)
			if err != nil {
				t.Fatal(err)
			}

			if got := Names(parts); !slices.Equal(got, tc.want) {
				t.Fatalf("parts %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPlanDetails(t *testing.T) {
	t.Parallel()

	files := appFiles{"config/queue.php": redisQueue, "package.json": devPackage, "pnpm-lock.yaml": ""}

	parts, err := Plan(project(t, files), withGroups("mail"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	want := []Part{
		{Name: "serve", Kind: Serve, Watch: true, Group: "", Process: devconfig.Process{}},
		{Name: "queue:mail", Kind: Queue, Watch: true, Group: "mail", Process: devconfig.Process{}},
		{Name: "vite", Kind: Process, Watch: false, Group: "", Process: devconfig.Process{
			Run: devconfig.Command{"pnpm", "run", "dev"}, Watch: false, Cwd: "", Env: nil,
		}},
	}

	if !slices.EqualFunc(parts, want, func(a, b Part) bool {
		return a.Name == b.Name && a.Kind == b.Kind && a.Watch == b.Watch && a.Group == b.Group &&
			slices.Equal(a.Process.Run, b.Process.Run)
	}) {
		t.Fatalf("parts %+v, want %+v", parts, want)
	}
}

func TestPlanRejectsUnknownNamesWithTheList(t *testing.T) {
	t.Parallel()

	files := appFiles{
		"composer.lock": reverbLock, "config/queue.php": redisQueue, "package.json": devPackage,
	}
	cfg := withProcess(withGroups("mail", "bulk"), "horizon", "php", "artisan", "horizon")

	for _, selection := range [][2][]string{{{"nope"}, nil}, {nil, {"queue:nope"}}, {{"serve"}, {"qeue"}}} {
		_, err := Plan(project(t, files), cfg, selection[0], selection[1])
		if !errors.Is(err, ErrUnknownPart) {
			t.Fatalf("%q: %v, want ErrUnknownPart", selection, err)
		}

		if want := "parts: " + testPartsList; !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: %v does not list %q", selection, err, want)
		}
	}
}

func TestPlanRejectsAProcessNamedLikeABuiltIn(t *testing.T) {
	t.Parallel()

	_, err := Plan(project(t, appFiles{}), withProcess(devconfig.Defaults(), "serve", "php", "-S"), nil, nil)
	if !errors.Is(err, errDuplicatePart) {
		t.Fatalf("got %v, want errDuplicatePart", err)
	}
}

func TestNodePackageManager(t *testing.T) {
	t.Parallel()

	cases := []struct {
		files []string
		want  PackageManager
	}{
		{files: nil, want: NPM},
		{files: []string{"package-lock.json"}, want: NPM},
		{files: []string{"pnpm-lock.yaml"}, want: PNPM},
		{files: []string{"yarn.lock"}, want: Yarn},
		{files: []string{"bun.lock"}, want: Bun},
		{files: []string{"bun.lockb"}, want: Bun},
		{files: []string{"yarn.lock", "pnpm-lock.yaml"}, want: PNPM},
	}

	for _, tc := range cases {
		app := fstest.MapFS{}
		for _, name := range tc.files {
			app[name] = &fstest.MapFile{Data: nil, Mode: 0, ModTime: time.Time{}, Sys: nil}
		}

		if got := NodePackageManager(app); got != tc.want {
			t.Errorf("%q: %s, want %s", tc.files, got, tc.want)
		}
	}
}
