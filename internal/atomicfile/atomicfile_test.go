package atomicfile_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/atomicfile"
)

const (
	fileName = "state.json"
	filePerm = fs.FileMode(0o640)
)

func entries(t *testing.T, dir string) []string {
	t.Helper()

	found, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	names := make([]string, 0, len(found))
	for _, entry := range found {
		names = append(names, entry.Name())
	}

	return names
}

func TestWriteReplacesTheFileWithItsPermission(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, fileName)

	for _, content := range []string{"first\n", "second\n"} {
		err := atomicfile.Write(path, []byte(content), filePerm)
		if err != nil {
			t.Fatalf("Write(%q) = %v", content, err)
		}

		got, err := fs.ReadFile(os.DirFS(dir), fileName)
		if err != nil || string(got) != content {
			t.Fatalf("content %q (%v), want %q", got, err, content)
		}
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}

	if info.Mode().Perm() != filePerm {
		t.Errorf("permission %s, want %s", info.Mode().Perm(), filePerm)
	}

	if got := entries(t, dir); len(got) != 1 || got[0] != fileName {
		t.Errorf("directory holds %q, want only %s", got, fileName)
	}
}

func TestWriteFailureKeepsTheOldFileAndNoTemporary(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	target := filepath.Join(dir, fileName)

	err := os.Mkdir(target, 0o750)
	if err != nil {
		t.Fatalf("create %s: %v", target, err)
	}

	sentinel := filepath.Join(target, "kept")

	err = os.WriteFile(sentinel, nil, 0o600)
	if err != nil {
		t.Fatalf("write %s: %v", sentinel, err)
	}

	err = atomicfile.Write(target, []byte("x"), filePerm)
	if err == nil {
		t.Fatal("Write over a non-empty directory succeeded")
	}

	_, err = os.Stat(sentinel)
	if err != nil {
		t.Errorf("the old content is gone: %v", err)
	}

	if got := entries(t, dir); len(got) != 1 || got[0] != fileName {
		t.Errorf("directory holds %q, want only %s", got, fileName)
	}
}

func TestWriteIntoAMissingDirectoryFails(t *testing.T) {
	t.Parallel()

	err := atomicfile.Write(filepath.Join(t.TempDir(), "missing", fileName), nil, filePerm)
	if err == nil {
		t.Fatal("Write into a missing directory succeeded")
	}
}
