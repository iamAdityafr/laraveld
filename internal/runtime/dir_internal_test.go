//go:build unix

package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirIsStablePerRealPath(t *testing.T) {
	t.Parallel()

	state := t.TempDir()
	root := filepath.Join(t.TempDir(), "shop")

	err := os.Mkdir(root, dirMode)
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")

	err = os.Symlink(root, link)
	if err != nil {
		t.Fatal(err)
	}

	direct, err := Dir(state, root)
	if err != nil {
		t.Fatal(err)
	}

	linked, err := Dir(state, link)
	if err != nil {
		t.Fatal(err)
	}

	key := filepath.Base(direct)
	if direct != linked || filepath.Dir(direct) != filepath.Join(state, appDir) ||
		!strings.HasPrefix(key, "shop"+keySeparator) || len(key) != len("shop"+keySeparator)+keyHexDigits {
		t.Fatalf("dirs %s and %s, want one shop-<16 hex> below %s", direct, linked, state)
	}
}

func TestStateHomeIgnoresARelativeXDGStateHome(t *testing.T) {
	t.Parallel()

	abs := t.TempDir()

	got, err := StateHome(func(string) string { return abs })
	if err != nil || got != abs {
		t.Fatalf("absolute: %s, %v; want %s", got, err, abs)
	}

	got, err = StateHome(func(string) string { return "relative" })
	if err != nil || !strings.HasSuffix(got, defaultStateHome) {
		t.Fatalf("relative: %s, %v; want ~/%s", got, err, defaultStateHome)
	}
}

func TestAPartLockedByAnotherCommandIsRefusedWithTheHoldersPID(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "app")

	first, err := Acquire(dir, []string{"serve", "queue:default"}, 4100)
	if err != nil {
		t.Fatal(err)
	}

	_, err = Acquire(dir, []string{"ws", "serve"}, 4200)

	var locked *LockedError
	if !errors.As(err, &locked) || !errors.Is(err, ErrLocked) || locked.PID != 4100 {
		t.Fatalf("second acquire: %v, want ErrLocked held by 4100", err)
	}

	other, err := Acquire(dir, []string{"ws"}, 4200)
	if err != nil {
		t.Fatalf("acquire a part nobody holds: %v; the failed acquire must not keep ws", err)
	}

	err = errors.Join(first.Release(), other.Release())
	if err != nil {
		t.Fatal(err)
	}

	again, err := Acquire(dir, []string{"serve"}, 4300)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}

	err = again.Release()
	if err != nil {
		t.Fatal(err)
	}
}
