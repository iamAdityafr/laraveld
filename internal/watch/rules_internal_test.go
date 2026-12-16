package watch

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestLaravelDefaultsRules(t *testing.T) {
	t.Parallel()

	parsed, err := parseRules(LaravelDefaults.Include, LaravelDefaults.Exclude)
	if err != nil {
		t.Fatalf("parseRules(LaravelDefaults) = %v", err)
	}

	reported := map[string]bool{
		"app/Models/User.php":               true,
		"appx/file.php":                     false,
		"bootstrap/app.php":                 true,
		"bootstrap/cache/packages.php":      false,
		"config/app.php":                    true,
		"resources/views/welcome.blade.php": true,
		"resources/js/app.js":               false,
		"storage/logs/laravel.log":          false,
		"vendor/autoload.php":               false,
		"node_modules/x/index.js":           false,
		".env":                              true,
		"composer.lock":                     true,
		"composer.json":                     false,
		"app/debug.log":                     false,
		"app/.User.php.swp":                 false,
		"app/User.php~":                     false,
	}
	for rel, want := range reported {
		if got := parsed.reported(rel); got != want {
			t.Errorf("reported(%q) = %t, want %t", rel, got, want)
		}
	}

	watched := map[string]bool{
		".":               true,
		"app":             true,
		"app/Models":      true,
		"resources":       true,
		"resources/views": true,
		"resources/js":    false,
		"bootstrap/cache": false,
		"vendor":          false,
		"storage":         false,
		".git":            false,
	}
	for rel, want := range watched {
		if got := parsed.watchedDir(rel); got != want {
			t.Errorf("watchedDir(%q) = %t, want %t", rel, got, want)
		}
	}
}

func TestStartRejectsInvalidOptions(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	file := writeFile(t, root, "file")

	cases := []struct {
		name string
		opts Options
	}{
		{name: "no root", opts: Options{Root: "", Include: []string{"app"}, Exclude: nil, Debounce: 0}},
		{
			name: "missing root",
			opts: Options{Root: filepath.Join(root, "missing"), Include: []string{"app"}, Exclude: nil, Debounce: 0},
		},
		{name: "root is a file", opts: Options{Root: file, Include: []string{"app"}, Exclude: nil, Debounce: 0}},
		{name: "no include", opts: Options{Root: root, Include: nil, Exclude: nil, Debounce: 0}},
		{name: "empty include", opts: Options{Root: root, Include: []string{""}, Exclude: nil, Debounce: 0}},
		{name: "absolute include", opts: Options{Root: root, Include: []string{"/app"}, Exclude: nil, Debounce: 0}},
		{name: "root include", opts: Options{Root: root, Include: []string{"."}, Exclude: nil, Debounce: 0}},
		{name: "escaping include", opts: Options{Root: root, Include: []string{"../app"}, Exclude: nil, Debounce: 0}},
		{name: "bare star", opts: Options{Root: root, Include: []string{"app"}, Exclude: []string{"*"}, Debounce: 0}},
		{
			name: "star path",
			opts: Options{Root: root, Include: []string{"app"}, Exclude: []string{"*a/b"}, Debounce: 0},
		},
		{
			name: "negative debounce",
			opts: Options{Root: root, Include: []string{"app"}, Exclude: nil, Debounce: -time.Second},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := Start(t.Context(), tc.opts); err == nil {
				t.Errorf("Start(%+v) succeeded, want an error", tc.opts)
			}
		})
	}
}

func TestWatchErrorNamesTheLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		cause error
		hint  string
	}{
		{cause: syscall.ENOSPC, hint: "fs.inotify.max_user_watches"},
		{cause: syscall.EMFILE, hint: "ulimit -n"},
		{cause: fsnotify.ErrEventOverflow, hint: "fs.inotify.max_queued_events"},
	}

	for _, tc := range cases {
		err := watchError("add watch on", "/app", fmt.Errorf("inotify_add_watch: %w", tc.cause))
		if !errors.Is(err, tc.cause) {
			t.Errorf("watchError(%v) = %v, does not wrap the cause", tc.cause, err)
		}

		if !strings.Contains(err.Error(), tc.hint) || !strings.Contains(err.Error(), "/app") {
			t.Errorf("watchError(%v) = %q, want it to name %q and the path", tc.cause, err, tc.hint)
		}
	}
}

func TestBatchMerge(t *testing.T) {
	t.Parallel()

	first := Batch{Paths: []string{"a", "c"}, At: time.Unix(1, 0).UTC(), Err: nil}
	second := Batch{Paths: []string{"b", "c"}, At: time.Unix(2, 0).UTC(), Err: nil}

	got := first.merge(second)
	if want := []string{"a", "b", "c"}; !slices.Equal(got.Paths, want) {
		t.Errorf("merge paths = %q, want %q", got.Paths, want)
	}

	if !got.At.Equal(second.At) {
		t.Errorf("merge At = %s, want %s", got.At, second.At)
	}
}
