package laravel

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stubbedev/laraveld/internal/testfs"
)

func TestFindRootWalksUp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Write(t, filepath.Join(dir, ArtisanFile), "<?php\n")

	sub := filepath.Join(dir, "app", "Http")
	testfs.Mkdir(t, sub)

	got, err := FindRoot(sub)
	if err != nil {
		t.Fatalf("FindRoot: %v", err)
	}

	if got != dir {
		t.Errorf("FindRoot = %q, want %q", got, dir)
	}
}

func TestFindRootOutsideAnyApp(t *testing.T) {
	t.Parallel()

	_, err := FindRoot(t.TempDir())
	if !errors.Is(err, ErrNoRoot) {
		t.Errorf("FindRoot error = %v, want ErrNoRoot", err)
	}
}

func TestIsRootRejectsArtisanDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, ArtisanFile))

	if IsRoot(dir) {
		t.Error("IsRoot = true for a directory named artisan")
	}
}
