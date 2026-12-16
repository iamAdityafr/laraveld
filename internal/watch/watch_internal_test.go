package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testDebounce   = 50 * time.Millisecond
	receiveTimeout = 10 * time.Second
	burstSize      = 500
)

func writeFile(t *testing.T, root, rel string) string {
	t.Helper()

	name := filepath.Join(root, filepath.FromSlash(rel))

	err := os.MkdirAll(filepath.Dir(name), 0o750)
	if err != nil {
		t.Fatalf("create parent of %s: %v", name, err)
	}

	err = os.WriteFile(name, []byte(rel), 0o600)
	if err != nil {
		t.Fatalf("write %s: %v", name, err)
	}

	return name
}

func mkdir(t *testing.T, root, rel string) string {
	t.Helper()

	name := filepath.Join(root, filepath.FromSlash(rel))

	err := os.MkdirAll(name, 0o750)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}

	return name
}

func startWatcher(t *testing.T, opts Options) *watcher {
	t.Helper()

	w, err := start(t.Context(), opts)
	if err != nil {
		t.Fatalf("start(%+v) = %v", opts, err)
	}

	return w
}

func appOptions(root string, debounce time.Duration, exclude ...string) Options {
	return Options{Root: root, Include: []string{"app"}, Exclude: exclude, Debounce: debounce}
}

func receive(t *testing.T, batches <-chan Batch) Batch {
	t.Helper()

	select {
	case b, ok := <-batches:
		if !ok {
			t.Fatal("batch channel closed")
		}

		if b.Err != nil {
			t.Fatalf("watch failed: %v", b.Err)
		}

		return b
	case <-time.After(receiveTimeout):
		t.Fatalf("no batch within %s", receiveTimeout)

		return Batch{}
	}
}

func receiveAll(t *testing.T, batches <-chan Batch, want ...string) []string {
	t.Helper()

	var seen []string

	for !containsAll(seen, want) {
		seen = append(seen, receive(t, batches).Paths...)
	}

	return seen
}

func containsAll(paths, want []string) bool {
	for _, w := range want {
		if !slices.Contains(paths, w) {
			return false
		}
	}

	return true
}

func assertQuiet(t *testing.T, batches <-chan Batch, wait time.Duration) {
	t.Helper()

	select {
	case b := <-batches:
		t.Errorf("unexpected batch %q (err %v)", b.Paths, b.Err)
	case <-time.After(wait):
	}
}

func watchesUnder(w *watcher, dir string) []string {
	var under []string

	for _, p := range w.fs.WatchList() {
		if p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) {
			under = append(under, p)
		}
	}

	return under
}

func TestFileLifecycleIsReported(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mkdir(t, root, "app")
	w := startWatcher(t, appOptions(root, testDebounce))

	original := filepath.Join(root, "app", "a.php")
	renamed := filepath.Join(root, "app", "b.php")

	steps := []struct {
		name string
		act  func() error
		want []string
	}{
		{
			name: "create",
			act:  func() error { return os.WriteFile(original, []byte("a"), 0o600) },
			want: []string{"app/a.php"},
		},
		{
			name: "modify",
			act:  func() error { return os.WriteFile(original, []byte("b"), 0o600) },
			want: []string{"app/a.php"},
		},
		{
			name: "rename",
			act:  func() error { return os.Rename(original, renamed) },
			want: []string{"app/a.php", "app/b.php"},
		},
		{name: "delete", act: func() error { return os.Remove(renamed) }, want: []string{"app/b.php"}},
	}

	for _, step := range steps {
		err := step.act()
		if err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}

		receiveAll(t, w.out, step.want...)
	}
}

func TestBurstIsOneBatch(t *testing.T) {
	t.Parallel()

	const debounce = 300 * time.Millisecond

	root := t.TempDir()
	mkdir(t, root, "app")
	w := startWatcher(t, appOptions(root, debounce))

	want := make([]string, 0, burstSize)
	for i := range burstSize {
		rel := fmt.Sprintf("app/f%03d.php", i)
		writeFile(t, root, rel)
		want = append(want, rel)
	}

	got := receive(t, w.out)
	if !slices.Equal(got.Paths, want) {
		t.Errorf("burst batch has %d paths, want the %d written", len(got.Paths), len(want))
	}

	assertQuiet(t, w.out, 3*debounce)
}

func TestNewDirectoriesAreWatchedAndExcludesAreNot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mkdir(t, root, "app/cache/sub")
	excluded := filepath.Join(root, "app", "cache")
	w := startWatcher(t, appOptions(root, testDebounce, "app/cache", "*.log"))

	if got := watchesUnder(w, excluded); len(got) != 0 {
		t.Fatalf("excluded directory holds watches at start: %q", got)
	}

	writeFile(t, root, "app/new/deep/x.php")
	writeFile(t, root, "app/new/debug.log")
	writeFile(t, root, "app/cache/y.php")
	writeFile(t, root, "app/cache/later/z.php")
	writeFile(t, root, "app/sentinel.php")

	seen := receiveAll(t, w.out, "app/new/deep/x.php", "app/sentinel.php")
	for _, p := range seen {
		if strings.HasPrefix(p, "app/cache") || strings.HasSuffix(p, ".log") {
			t.Errorf("excluded path %q reported", p)
		}
	}

	if got := watchesUnder(w, excluded); len(got) != 0 {
		t.Errorf("excluded directory holds watches: %q", got)
	}

	deep := filepath.Join(root, "app", "new", "deep")
	if !slices.Contains(w.fs.WatchList(), deep) {
		t.Errorf("new directory %s holds no watch; watches: %q", deep, w.fs.WatchList())
	}
}

func TestRemovedDirectoriesDropTheirWatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	deleted := mkdir(t, root, "app/deleted/sub")
	moved := mkdir(t, root, "app/moved/sub")
	w := startWatcher(t, appOptions(root, testDebounce))

	for _, dir := range []string{deleted, moved} {
		if !slices.Contains(w.fs.WatchList(), dir) {
			t.Fatalf("%s holds no watch at start", dir)
		}
	}

	err := os.RemoveAll(filepath.Dir(deleted))
	if err != nil {
		t.Fatalf("remove %s: %v", deleted, err)
	}

	err = os.Rename(filepath.Dir(moved), filepath.Join(root, "outside"))
	if err != nil {
		t.Fatalf("move %s: %v", moved, err)
	}

	receiveAll(t, w.out, "app/deleted", "app/moved")

	for _, dir := range []string{filepath.Dir(deleted), filepath.Dir(moved), filepath.Join(root, "outside")} {
		if got := watchesUnder(w, dir); len(got) != 0 {
			t.Errorf("%s still holds watches: %q", dir, got)
		}
	}
}

func TestMissingIncludesArePickedUp(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	w := startWatcher(t, Options{
		Root:     root,
		Include:  []string{"lang", "resources/views", ".env"},
		Exclude:  nil,
		Debounce: testDebounce,
	})

	writeFile(t, root, "README.md")
	writeFile(t, root, "resources/js/app.js")
	writeFile(t, root, "resources/views/emails/welcome.blade.php")
	writeFile(t, root, "lang/en/auth.php")
	writeFile(t, root, ".env")

	seen := receiveAll(t, w.out, "resources/views/emails/welcome.blade.php", "lang/en/auth.php", ".env")
	for _, p := range seen {
		if p == "README.md" || strings.HasPrefix(p, "resources/js") {
			t.Errorf("path outside the includes reported: %q", p)
		}
	}
}

func TestBusyConsumerGetsOneMergedBatch(t *testing.T) {
	t.Parallel()

	const bursts = 3

	root := t.TempDir()
	mkdir(t, root, "app")
	w := startWatcher(t, appOptions(root, testDebounce))

	want := make([]string, 0, bursts)
	for i := range bursts {
		rel := fmt.Sprintf("app/burst%d.php", i)
		writeFile(t, root, rel)
		want = append(want, rel)
		time.Sleep(4 * testDebounce)
	}

	got := receive(t, w.out)
	if !slices.Equal(got.Paths, want) {
		t.Errorf("merged batch = %q, want %q", got.Paths, want)
	}

	assertQuiet(t, w.out, 4*testDebounce)
}

func TestStartPublicChannel(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	mkdir(t, root, "app")

	batches, err := Start(t.Context(), appOptions(root, testDebounce))
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	writeFile(t, root, "app/a.php")

	got := receive(t, batches)
	if !slices.Equal(got.Paths, []string{"app/a.php"}) || got.At.IsZero() {
		t.Errorf("batch = %+v, want app/a.php with a closing time", got)
	}
}
