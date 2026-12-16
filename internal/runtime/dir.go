//go:build unix

// Package runtime is the state directory of a running laraveld for one app:
// where it lives, and the lock that keeps a second command off the same app.
package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	// StateHomeEnv is the XDG variable for the base of state directories.
	StateHomeEnv = "XDG_STATE_HOME"

	appDir       = "laraveld"
	keyHexDigits = 16
	keySeparator = "-"
	lockFile     = "lock"
	dirMode      = 0o700
	fileMode     = 0o600
	maxPIDBytes  = 24
)

// ErrLocked is a runtime directory whose lock another process holds.
var ErrLocked = errors.New("already running")

var defaultStateHome = filepath.Join(".local", "state")

// LockedError is ErrLocked for the lock at Path, held by PID; PID is 0 when
// the holder has not recorded it yet.
type LockedError struct {
	Path string
	PID  int
}

// Error names the lock and its holder.
func (e *LockedError) Error() string {
	if e.PID == 0 {
		return fmt.Sprintf("%s: %v", e.Path, ErrLocked)
	}

	return fmt.Sprintf("%s: %v as pid %d", e.Path, ErrLocked, e.PID)
}

// Unwrap returns ErrLocked.
func (e *LockedError) Unwrap() error { return ErrLocked }

// StateHome is the base of state directories: $XDG_STATE_HOME when it is an
// absolute path, as the XDG spec requires, else ~/.local/state.
func StateHome(getenv func(string) string) (string, error) {
	if home := getenv(StateHomeEnv); filepath.IsAbs(home) {
		return home, nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the state directory: %w", err)
	}

	return filepath.Join(home, defaultStateHome), nil
}

// Dir is the runtime directory of the app at root below stateHome:
// laraveld/<base>-<key>, where key is the first 16 hex digits of the SHA-256
// of root's resolved path, so every path to one app names the same directory.
func Dir(stateHome, root string) (string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve the app root %s: %w", root, err)
	}

	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve the app root %s: %w", root, err)
	}

	sum := sha256.Sum256([]byte(resolved))
	key := filepath.Base(resolved) + keySeparator + hex.EncodeToString(sum[:])[:keyHexDigits]

	return filepath.Join(stateHome, appDir, key), nil
}

// Lock is the held lock of a runtime directory.
type Lock struct {
	file *os.File
}

// Acquire creates dir and takes its lock without waiting, recording pid in
// the lock file. When another process holds the lock it returns a
// *LockedError.
func Acquire(dir string, pid int) (*Lock, error) {
	err := os.MkdirAll(dir, dirMode)
	if err != nil {
		return nil, fmt.Errorf("create the runtime directory: %w", err)
	}

	path := filepath.Join(dir, lockFile)

	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, fileMode) //nolint:gosec // G304: our own runtime file
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, errors.Join(&LockedError{Path: path, PID: holder(file)}, file.Close())
	}

	if err != nil {
		return nil, errors.Join(fmt.Errorf("lock %s: %w", path, err), file.Close())
	}

	lock := &Lock{file: file}

	err = lock.record(strconv.Itoa(pid) + "\n")
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}

	return lock, nil
}

// Release clears the recorded pid and releases the lock.
func (l *Lock) Release() error {
	return errors.Join(l.record(""), l.file.Close())
}

func (l *Lock) record(content string) error {
	err := l.file.Truncate(0)
	if err != nil {
		return fmt.Errorf("clear %s: %w", l.file.Name(), err)
	}

	_, err = l.file.WriteAt([]byte(content), 0)
	if err != nil {
		return fmt.Errorf("write %s: %w", l.file.Name(), err)
	}

	return nil
}

func holder(file *os.File) int {
	raw := make([]byte, maxPIDBytes)

	n, err := file.ReadAt(raw, 0)
	if n == 0 && err != nil {
		return 0
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw[:n])))
	if err != nil {
		return 0
	}

	return pid
}
