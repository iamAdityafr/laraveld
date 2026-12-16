// Package testfs builds file trees for tests.
package testfs

import (
	"os"
	"testing"
)

const (
	dirPerm  = 0o750
	filePerm = 0o600
)

// Mkdir creates the directory p and its parents, failing the test on error.
func Mkdir(t *testing.T, p string) {
	t.Helper()

	err := os.MkdirAll(p, dirPerm)
	if err != nil {
		t.Fatal(err)
	}
}

// Write writes content to the file p, failing the test on error.
func Write(t *testing.T, p, content string) {
	t.Helper()

	err := os.WriteFile(p, []byte(content), filePerm)
	if err != nil {
		t.Fatal(err)
	}
}
