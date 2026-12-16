//go:build unix

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// StateFile is one command's state file: every Update rewrites it whole, so a
// reader sees the state before or after an update, never part of one. It is
// safe for concurrent use.
type StateFile struct {
	path    string
	mu      sync.Mutex
	state   State
	changed chan struct{}
}

func createStateFile(dir string, state State) (*StateFile, error) {
	file := &StateFile{path: statePath(dir, state.PID), mu: sync.Mutex{}, state: state, changed: make(chan struct{})}

	err := writeJSONAtomic(file.path, state)
	if err != nil {
		return nil, err
	}

	return file, nil
}

// Update applies change to the part named name and rewrites the file.
func (f *StateFile) Update(name string, change func(Part) Part) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	next, err := f.state.with(name, change)
	if err != nil {
		return err
	}

	err = writeJSONAtomic(f.path, next)
	if err != nil {
		return err
	}

	f.state = next
	close(f.changed)
	f.changed = make(chan struct{})

	return nil
}

// State is the state as last written.
func (f *StateFile) State() State {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.state
}

// Await waits until done holds for the state and returns it, or returns the
// state as it is with ctx's error once ctx ends.
func (f *StateFile) Await(ctx context.Context, done func(State) bool) (State, error) {
	for {
		f.mu.Lock()
		state, changed := f.state, f.changed
		f.mu.Unlock()

		if done(state) {
			return state, nil
		}

		select {
		case <-ctx.Done():
			return state, fmt.Errorf("wait for the parts: %w", ctx.Err())
		case <-changed:
		}
	}
}

func (f *StateFile) remove() error {
	return removeFile(f.path)
}

func writeJSONAtomic(path string, v any) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	err = json.NewEncoder(temp).Encode(v)
	err = errors.Join(err, temp.Close())

	if err == nil {
		err = os.Rename(temp.Name(), path)
	}

	if err != nil {
		return errors.Join(fmt.Errorf("write %s: %w", path, err), removeFile(temp.Name()))
	}

	return nil
}
