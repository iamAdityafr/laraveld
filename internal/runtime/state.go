//go:build unix

package runtime

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Phase is where a part is in its lifecycle.
type Phase string

// The phases of a part.
const (
	// PhaseStarting is a part that has not started yet, or whose process
	// exited and has not been started again.
	PhaseStarting Phase = "starting"
	// PhaseRunning is a part that runs.
	PhaseRunning Phase = "running"
	// PhaseBackoff is a part that crashed and waits to be started again.
	PhaseBackoff Phase = "backoff"
	// PhaseGaveUp is a part that crashed too often and waits for a change or
	// a restart.
	PhaseGaveUp Phase = "gave_up"
	// PhaseStopped is a part that was stopped.
	PhaseStopped Phase = "stopped"
)

const (
	stateFilePrefix = "state."
	stateFileSuffix = ".json"
)

var (
	// ErrNotRunning is an app no laraveld command runs a part of.
	ErrNotRunning = errors.New("nothing runs for this app")
	// ErrUnknownPart is a part name no running command owns.
	ErrUnknownPart = errors.New("no such part")
)

// QueueCounts are the numbers of a queue group's part.
type QueueCounts struct {
	Workers  int   `json:"workers"`
	Draining int   `json:"draining"`
	Pending  int64 `json:"pending"`
	Reserved int64 `json:"reserved"`
	Delayed  int64 `json:"delayed"`
}

// Part is the state of one part. Fields that do not apply to the part or its
// phase are zero and omitted from JSON.
type Part struct {
	*QueueCounts

	Name              string    `json:"name"`
	State             Phase     `json:"state"`
	PID               int       `json:"pid,omitempty"`
	Host              string    `json:"host,omitempty"`
	Port              int       `json:"port,omitempty"`
	URL               string    `json:"url,omitempty"`
	Profile           string    `json:"profile,omitempty"`
	Restarts          int       `json:"restarts,omitempty"`
	LastRestartAt     time.Time `json:"last_restart_at,omitzero"`
	LastRestartReason string    `json:"last_restart_reason,omitempty"`
	ExitCode          *int      `json:"exit_code,omitempty"`
	NextStartAt       time.Time `json:"next_start_at,omitzero"`
	Error             string    `json:"error,omitempty"`
}

// Start is p once its process pid started.
func (p Part) Start(pid int) Part {
	p.State, p.PID, p.ExitCode, p.NextStartAt, p.Error = PhaseRunning, pid, nil, time.Time{}, ""

	return p
}

// Restart is p once its process pid started again at at, for reason.
func (p Part) Restart(pid int, at time.Time, reason string) Part {
	p = p.Start(pid)
	p.Restarts++
	p.LastRestartAt, p.LastRestartReason = at, reason

	return p
}

// Exit is p once its process exited with code.
func (p Part) Exit(code int) Part {
	p.State, p.PID, p.ExitCode = PhaseStarting, 0, &code

	return p
}

// Backoff is p waiting to be started again at until.
func (p Part) Backoff(until time.Time) Part {
	p.State, p.NextStartAt = PhaseBackoff, until

	return p
}

// GiveUp is p once it stopped trying, for reason.
func (p Part) GiveUp(reason string) Part {
	p.State, p.PID, p.NextStartAt, p.Error = PhaseGaveUp, 0, time.Time{}, reason

	return p
}

// Stop is p once it was stopped.
func (p Part) Stop() Part {
	p.State, p.PID, p.NextStartAt = PhaseStopped, 0, time.Time{}

	return p
}

// Measure is the queue group's part p with counts.
func (p Part) Measure(counts QueueCounts) Part {
	p.State, p.QueueCounts = PhaseRunning, &counts

	return p
}

// Address is where the part listens, or "" when it does not.
func (p Part) Address() string {
	if p.Port == 0 {
		return ""
	}

	return net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
}

// State is what one command runs for an app.
type State struct {
	Root      string    `json:"root"`
	PID       int       `json:"pid"`
	Command   string    `json:"command"`
	StartedAt time.Time `json:"started_at"`
	Parts     []Part    `json:"parts"`
}

// Names are the names of s's parts, in order.
func (s State) Names() []string {
	names := make([]string, len(s.Parts))
	for i, part := range s.Parts {
		names[i] = part.Name
	}

	return names
}

// Find returns the part named name.
func (s State) Find(name string) (Part, bool) {
	i := slices.IndexFunc(s.Parts, func(part Part) bool { return part.Name == name })
	if i < 0 {
		return Part{}, false
	}

	return s.Parts[i], true
}

func (s State) with(name string, change func(Part) Part) (State, error) {
	i := slices.IndexFunc(s.Parts, func(part Part) bool { return part.Name == name })
	if i < 0 {
		return State{}, fmt.Errorf("%w %q; parts: %s", ErrUnknownPart, name, strings.Join(s.Names(), ", "))
	}

	s.Parts = slices.Clone(s.Parts)
	s.Parts[i] = change(s.Parts[i])

	return s, nil
}

// Status is what runs for one app: the state of every command running parts
// of it, oldest first.
type Status struct {
	Root     string  `json:"root"`
	Running  bool    `json:"running"`
	Commands []State `json:"commands,omitempty"`
}

// Parts are the parts of every command, in order.
func (s Status) Parts() []Part {
	var parts []Part
	for _, state := range s.Commands {
		parts = append(parts, state.Parts...)
	}

	return parts
}

// Names are the names of every command's parts, in order.
func (s Status) Names() []string { return namesOf(s.Commands) }

func namesOf(states []State) []string {
	var names []string
	for _, state := range states {
		names = append(names, state.Names()...)
	}

	return names
}

// ReadStatus reads what runs for the app at root, whose runtime directory is
// dir, as Commands does.
func ReadStatus(dir, root string) (Status, error) {
	states, err := Commands(dir)
	if err != nil {
		return Status{}, err
	}

	return Status{Root: root, Running: len(states) > 0, Commands: states}, nil
}

// Commands reads the state of every command running parts of the app of dir,
// oldest first, after removing what commands that died left behind. A
// missing dir runs nothing.
func Commands(dir string) ([]State, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read the runtime directory: %w", err)
	}

	var states []State

	for _, entry := range entries {
		if !isStateFile(entry.Name()) {
			continue
		}

		state, live, err := readOwner(dir, entry.Name())
		if err != nil {
			return nil, err
		}

		if live {
			states = append(states, state)
		}
	}

	slices.SortFunc(states, func(a, b State) int {
		return cmp.Or(a.StartedAt.Compare(b.StartedAt), cmp.Compare(a.PID, b.PID))
	})

	return states, nil
}

func readOwner(dir, name string) (State, bool, error) {
	path := filepath.Join(dir, name)

	raw, err := os.ReadFile(path) //nolint:gosec // G304: our own runtime file
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, false, nil
	}

	if err != nil {
		return State{}, false, fmt.Errorf("read %s: %w", path, err)
	}

	var state State

	err = json.Unmarshal(raw, &state)
	if err != nil {
		return State{}, false, fmt.Errorf("parse %s: %w", path, err)
	}

	stale, err := isStale(dir, state)
	if err != nil || !stale {
		return state, err == nil, err
	}

	return State{}, false, errors.Join(removeFile(path), removeFile(socketPath(dir, state.PID)))
}

func isStale(dir string, state State) (bool, error) {
	err := syscall.Kill(state.PID, 0)
	if !errors.Is(err, syscall.ESRCH) {
		return false, nil
	}

	for _, name := range state.Names() {
		free, err := lockFree(lockPath(dir, name))
		if err != nil || !free {
			return false, err
		}
	}

	return true, nil
}

func statePath(dir string, pid int) string {
	return filepath.Join(dir, stateFilePrefix+strconv.Itoa(pid)+stateFileSuffix)
}

func isStateFile(fileName string) bool {
	digits, ok := strings.CutPrefix(fileName, stateFilePrefix)
	if !ok {
		return false
	}

	digits, ok = strings.CutSuffix(digits, stateFileSuffix)
	if !ok {
		return false
	}

	pid, err := strconv.Atoi(digits)

	return err == nil && pid > 0
}
