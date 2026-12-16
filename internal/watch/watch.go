// Package watch reports changes below an app root as debounced batches,
// watching included directories recursively through the platform's native
// notification API (inotify, kqueue).
package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
)

const defaultDebounce = 150 * time.Millisecond

var errEventsClosed = errors.New("watch: event stream closed")

// Options selects what Start watches.
type Options struct {
	// Root is the app root that Include and Exclude are relative to.
	Root string
	// Include lists paths relative to Root; directories are watched
	// recursively. A path that does not exist yet is picked up once it appears.
	Include []string
	// Exclude lists path prefixes relative to Root and "*suffix" patterns such
	// as "*.log". An excluded directory holds no watch.
	Exclude []string
	// Debounce is the quiet period that ends a batch; zero means 150ms.
	Debounce time.Duration
}

// LaravelDefaults holds the include and exclude lists for a Laravel app; set
// Root before passing it to Start.
//
//nolint:gochecknoglobals // the one shared definition of the Laravel watch set, shown in help
var LaravelDefaults = Options{
	Root: "",
	Include: []string{
		"app", "bootstrap", "config", "database", "lang", "resources/views", "routes", composerLock, envFile,
	},
	Exclude: []string{
		"bootstrap/cache", "storage", "vendor", "node_modules", "public", ".git", "*.log", "*.swp", "*~",
	},
	Debounce: defaultDebounce,
}

// Batch is the set of paths that changed until Debounce passed without
// another change.
type Batch struct {
	// Paths are relative to Root, slash separated, sorted and deduplicated.
	Paths []string
	// At is when the batch closed.
	At time.Time
	// Err is set on the last batch when watching failed; the channel is
	// closed after it.
	Err error
}

func (b Batch) merge(next Batch) Batch {
	paths := slices.Concat(b.Paths, next.Paths)
	slices.Sort(paths)

	return Batch{Paths: slices.Compact(paths), At: next.At, Err: next.Err}
}

type watcher struct {
	fs       *fsnotify.Watcher
	root     string
	rules    rules
	debounce time.Duration
	dirs     map[string]struct{}
	out      chan Batch
}

// Start watches opts.Root until ctx is done and sends a Batch for every burst
// of changes. A batch the consumer has not received yet absorbs later
// changes, so no change is lost while the consumer is busy. The channel is
// closed when ctx is done or after a batch carrying Err.
func Start(ctx context.Context, opts Options) (<-chan Batch, error) {
	w, err := start(ctx, opts)
	if err != nil {
		return nil, err
	}

	return w.out, nil
}

func start(ctx context.Context, opts Options) (*watcher, error) {
	parsed, err := parseRules(opts.Include, opts.Exclude)
	if err != nil {
		return nil, err
	}

	debounce, err := debounceOf(opts.Debounce)
	if err != nil {
		return nil, err
	}

	root, err := rootOf(opts.Root)
	if err != nil {
		return nil, err
	}

	notifier, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, watchError("start watching", root, err)
	}

	w := &watcher{
		fs:       notifier,
		root:     root,
		rules:    parsed,
		debounce: debounce,
		dirs:     make(map[string]struct{}),
		out:      make(chan Batch, 1),
	}

	_, err = w.watchTree(root)
	if err != nil {
		return nil, errors.Join(err, notifier.Close())
	}

	go w.run(ctx)

	return w, nil
}

func debounceOf(d time.Duration) (time.Duration, error) {
	switch {
	case d < 0:
		return 0, fmt.Errorf("watch: debounce %s is negative", d)
	case d == 0:
		return defaultDebounce, nil
	default:
		return d, nil
	}
}

func rootOf(root string) (string, error) {
	if root == "" {
		return "", errors.New("watch: no root")
	}

	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("watch: resolve root %q: %w", root, err)
	}

	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("watch: root: %w", err)
	}

	if !info.IsDir() {
		return "", fmt.Errorf("watch: root %s is not a directory", abs)
	}

	return abs, nil
}

func (w *watcher) run(ctx context.Context) {
	defer close(w.out)

	paths, err := w.watchEvents(ctx)

	err = errors.Join(err, w.fs.Close())
	if err != nil {
		deliver(w.out, Batch{Paths: paths, At: time.Now(), Err: err})
	}
}

func (w *watcher) watchEvents(ctx context.Context) ([]string, error) {
	pending := make(map[string]struct{})
	pendingPaths := func() []string { return slices.Sorted(maps.Keys(pending)) }

	var (
		timer *time.Timer
		fire  <-chan time.Time
	)

	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case ev, ok := <-w.fs.Events:
			if !ok {
				return pendingPaths(), errEventsClosed
			}

			paths, err := w.handle(ev)
			if err != nil {
				return pendingPaths(), err
			}

			if len(paths) == 0 {
				continue
			}

			for _, p := range paths {
				pending[p] = struct{}{}
			}

			if timer == nil {
				timer = time.NewTimer(w.debounce)
				fire = timer.C
			} else {
				timer.Reset(w.debounce)
			}
		case err, ok := <-w.fs.Errors:
			if !ok {
				return pendingPaths(), errEventsClosed
			}

			return pendingPaths(), watchError("read events for", w.root, err)
		case at := <-fire:
			deliver(w.out, Batch{Paths: pendingPaths(), At: at, Err: nil})
			clear(pending)

			timer, fire = nil, nil
		}
	}
}

func deliver(out chan Batch, b Batch) {
	select {
	case out <- b:
		return
	default:
	}

	select {
	case prev := <-out:
		b = prev.merge(b)
	default:
	}

	out <- b
}

func (w *watcher) handle(ev fsnotify.Event) ([]string, error) {
	if ev.Op == fsnotify.Chmod {
		return nil, nil
	}

	rel, err := w.rel(ev.Name)
	if err != nil {
		return nil, err
	}

	var paths []string
	if w.rules.reported(rel) {
		paths = append(paths, rel)
	}

	switch {
	case ev.Has(fsnotify.Rename):
		err = w.unwatch(ev.Name)
		if err != nil {
			return nil, err
		}
	case ev.Has(fsnotify.Remove):
		w.untrack(ev.Name)
	}

	if !ev.Has(fsnotify.Create) || !w.rules.watchedDir(rel) {
		return paths, nil
	}

	info, err := os.Lstat(ev.Name)
	if errors.Is(err, fs.ErrNotExist) {
		return paths, nil
	}

	if err != nil {
		return nil, fmt.Errorf("watch: inspect created %s: %w", ev.Name, err)
	}

	if !info.IsDir() {
		return paths, nil
	}

	found, err := w.watchTree(ev.Name)
	if err != nil {
		return nil, err
	}

	return append(paths, found...), nil
}

func (w *watcher) rel(name string) (string, error) {
	rel, err := filepath.Rel(w.root, name)
	if err != nil {
		return "", fmt.Errorf("watch: relate %s to root %s: %w", name, w.root, err)
	}

	return filepath.ToSlash(rel), nil
}

func (w *watcher) watchTree(dir string) ([]string, error) {
	var found []string

	err := filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("watch: scan %s: %w", name, err)
		}

		rel, err := w.rel(name)
		if err != nil {
			return err
		}

		if entry.IsDir() {
			if !w.rules.watchedDir(rel) {
				return filepath.SkipDir
			}

			err = w.add(name)
			if err != nil {
				return err
			}
		}

		if name != dir && w.rules.reported(rel) {
			found = append(found, rel)
		}

		return nil
	})

	return found, err
}

func (w *watcher) add(dir string) error {
	err := w.fs.Add(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return watchError("add watch on", dir, err)
	}

	w.dirs[dir] = struct{}{}

	return nil
}

func (w *watcher) untrack(name string) []string {
	if _, ok := w.dirs[name]; !ok {
		return nil
	}

	prefix := name + string(filepath.Separator)

	var gone []string

	for dir := range w.dirs {
		if dir == name || strings.HasPrefix(dir, prefix) {
			gone = append(gone, dir)
		}
	}

	for _, dir := range gone {
		delete(w.dirs, dir)
	}

	return gone
}

func (w *watcher) unwatch(name string) error {
	for _, dir := range w.untrack(name) {
		err := w.fs.Remove(dir)
		if err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) {
			return watchError("remove watch on", dir, err)
		}
	}

	return nil
}
