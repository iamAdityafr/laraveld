package serve

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/procgroup"
	"github.com/stubbedev/laraveld/internal/supervise"
	"github.com/stubbedev/laraveld/internal/watch"
)

const (
	codePath = "app/Http/Controllers/HomeController.php"
	testWait = 5 * time.Second
)

var errReloadFailed = errors.New("reload failed")

type fakeReload struct {
	runs    [][]string
	reports []error
	err     error
}

func (f *fakeReload) reloader(argv []string) Reloader {
	return Reloader{
		Argv: argv,
		Run: func(ctx context.Context, argv []string) error {
			if _, ok := ctx.Deadline(); !ok {
				return errors.New("reload ran without a deadline")
			}

			f.runs = append(f.runs, argv)

			return f.err
		},
		Report: func(_ []string, err error) { f.reports = append(f.reports, err) },
	}
}

func batch(paths ...string) watch.Batch {
	return watch.Batch{Paths: paths, At: time.Time{}, Err: nil}
}

func TestOnChange(t *testing.T) {
	t.Parallel()

	options := Options{PHP: devconfig.Command{"php"}, Host: "127.0.0.1", Port: 8000, Workers: 2}
	cases := []struct {
		name    string
		profile Profile
		paths   []string
		fail    error
		want    supervise.Action
		reloads int
	}{
		{"swoole reloads a code change", Octane(Swoole), []string{codePath}, nil, supervise.Ignore, 1},
		{"swoole restarts on .env", Octane(Swoole), []string{codePath, ".env"}, nil, supervise.Restart, 0},
		{"swoole restarts on composer.lock", Octane(Swoole), []string{"composer.lock"}, nil, supervise.Restart, 0},
		{"a failed reload restarts", Octane(Swoole), []string{codePath}, errReloadFailed, supervise.Restart, 1},
		{"frankenphp restarts a code change", Octane(FrankenPHP), []string{codePath}, nil, supervise.Restart, 0},
		{"frankenphp restarts on .env", Octane(FrankenPHP), []string{".env"}, nil, supervise.Restart, 0},
		{"artisan ignores a code change", Artisan(), []string{codePath}, nil, supervise.Ignore, 0},
	}

	for _, tc := range cases {
		fake := &fakeReload{runs: nil, reports: nil, err: tc.fail}

		var argv []string
		if tc.profile.Reload != nil {
			argv = tc.profile.Reload(options)
		}

		got := OnChange(tc.profile.OnChange, fake.reloader(argv))(t.Context(), batch(tc.paths...), nil)
		if got != tc.want || len(fake.runs) != tc.reloads || len(fake.reports) != tc.reloads {
			t.Errorf("%s: action %d after %d reloads (%d reports), want %d after %d",
				tc.name, got, len(fake.runs), len(fake.reports), tc.want, tc.reloads)

			continue
		}

		for i, run := range fake.runs {
			if !slices.Equal(run, argv) {
				t.Errorf("%s: reload ran %q, want %q", tc.name, run, argv)
			}

			if !errors.Is(fake.reports[i], tc.fail) {
				t.Errorf("%s: reported %v, want %v", tc.name, fake.reports[i], tc.fail)
			}
		}
	}
}

func TestOnChangeWithoutReloadCommandRestarts(t *testing.T) {
	t.Parallel()

	fake := &fakeReload{runs: nil, reports: nil, err: nil}
	react := func(watch.Kind) Reaction { return Reload }

	got := OnChange(react, fake.reloader(nil))(t.Context(), batch(codePath), nil)
	if got != supervise.Restart || len(fake.runs) != 0 || len(fake.reports) != 1 || fake.reports[0] == nil {
		t.Fatalf("action %d, runs %q, reports %v; want a reported failure and a restart", got, fake.runs, fake.reports)
	}
}

func TestWatchReload(t *testing.T) {
	t.Parallel()

	profile, err := ExternalReload(devconfig.Command{"reload-fpm"}).WithOnChange(devconfig.OnChangeNone)
	if err != nil {
		t.Fatal(err)
	}

	fake := &fakeReload{runs: nil, reports: nil, err: errReloadFailed}
	changes := make(chan watch.Batch, 3)
	changes <- batch(codePath)
	changes <- batch(".env")
	changes <- batch("composer.lock")
	close(changes)

	err = WatchReload(t.Context(), changes, nil, profile.OnChange, fake.reloader(profile.Reload(Options{})))
	if !errors.Is(err, errChangesClosed) {
		t.Fatalf("err = %v, want the closed change stream", err)
	}

	if len(fake.runs) != 2 || len(fake.reports) != 2 {
		t.Fatalf("ran %q with reports %v, want two reloads that kept watching after failing", fake.runs, fake.reports)
	}
}

func TestWatchReloadReloadsOnARestartRequest(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	fake := &fakeReload{runs: nil, reports: nil, err: nil}
	restarts := make(chan chan<- struct{})
	finished := make(chan error, 1)

	go func() {
		finished <- WatchReload(ctx, nil, restarts, codeOr(Reload, Reload), fake.reloader([]string{"true"}))
	}()

	done := make(chan struct{})
	restarts <- done
	<-done
	cancel()

	err := <-finished
	if err != nil || len(fake.runs) != 1 {
		t.Fatalf("err = %v, runs %q; want one reload", err, fake.runs)
	}
}

func TestWatchReloadStopsOnWatchError(t *testing.T) {
	t.Parallel()

	fake := &fakeReload{runs: nil, reports: nil, err: nil}
	changes := make(chan watch.Batch, 1)
	changes <- watch.Batch{Paths: nil, At: time.Time{}, Err: errReloadFailed}

	err := WatchReload(t.Context(), changes, nil, codeOr(Reload, Reload), fake.reloader([]string{"true"}))
	if !errors.Is(err, errReloadFailed) {
		t.Fatalf("err = %v, want the watch error", err)
	}
}

func TestGroupRunner(t *testing.T) {
	t.Parallel()

	var stderr strings.Builder

	run := GroupRunner(procgroup.Spec{Argv: nil, Dir: t.TempDir(), Env: nil, Stdout: nil, Stderr: &stderr}, time.Second)

	err := run(t.Context(), []string{"sh", "-c", "exit 0"})
	if err != nil {
		t.Fatalf("a successful command: %v", err)
	}

	err = run(t.Context(), []string{"sh", "-c", "echo broken >&2; exit 3"})
	if !errors.Is(err, errReloadExit) || !strings.Contains(err.Error(), "3") {
		t.Fatalf("a failing command: err = %v, want its exit code", err)
	}

	if stderr.String() != "broken\n" {
		t.Fatalf("stderr = %q, want the command's", stderr.String())
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()

	err = run(ctx, []string{"sleep", "300"})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > testWait {
		t.Fatalf("a command past its deadline: err = %v after %v, want the deadline", err, time.Since(start))
	}
}
