// Package laraveltest builds Laravel apps on disk for tests.
package laraveltest

import (
	"maps"
	"testing"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const artisanScript = "<?php\n"

// Files are an app's files by path relative to its root, slash separated.
type Files map[string]string

// App writes files below a new temporary directory, next to an artisan file
// that makes it a Laravel app root, and returns the root.
func App(t *testing.T, files Files) string {
	t.Helper()

	root := t.TempDir()
	tree := Files{laravel.ArtisanFile: artisanScript}
	maps.Copy(tree, files)
	testfs.WriteTree(t, root, tree)

	return root
}

// Project is the live-environment Project of App(t, files).
func Project(t *testing.T, files Files) *laravel.Project {
	t.Helper()

	return laravel.New(App(t, files), laravel.Options{EnvName: "", PHP: nil, Cache: nil})
}
