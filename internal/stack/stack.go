// Package stack decides which parts of an app's local stack run, and runs
// them together: each part on its own, restarted on the next change after it
// gives up, all stopped when the stack stops.
package stack

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/ws"
)

// The names of the built-in parts.
const (
	ServeName = "serve"
	QueueName = "queue"
	WSName    = "ws"
	ViteName  = "vite"

	// DefaultQueueGroup is the one queue group of an app that configures
	// none.
	DefaultQueueGroup = "default"
	// QueueDefaultKey is the config key of the app's default queue
	// connection.
	QueueDefaultKey = "queue.default"

	nameSeparator       = ":"
	queueConnectionsKey = "queue.connections."
	driverKey           = "driver"
	syncDriver          = "sync"
	packageJSON         = "package.json"
	devScript           = "dev"
)

var (
	// ErrUnknownPart is a name --only or --except gives that selects no part.
	ErrUnknownPart = errors.New("unknown part")

	errDuplicatePart = errors.New("names a built-in part")
)

// Kind is what runs a part.
type Kind int

// The kinds of parts.
const (
	// Serve is the app's web server.
	Serve Kind = iota
	// Queue is one autoscaled queue group.
	Queue
	// WS is the websocket server.
	WS
	// Process is a command of the processes in laraveld.json, or the asset
	// dev server.
	Process
)

// Part is one named piece of the stack.
type Part struct {
	// Name identifies the part in output and in --only and --except.
	Name string
	Kind Kind
	// Watch says whether the part reacts to the app's file changes.
	Watch bool
	// Group is the queue group of a Queue part.
	Group string
	// Process is the command of a Process part.
	Process devconfig.Process
}

// Plan decides what runs for the app: serve always; one queue:<group> part
// per queue group unless the queue connection is sync or unset; ws when the
// app has a websocket server; each of cfg.Processes; and vite, the
// package.json dev script run with the package manager of the lockfile, unless
// processes.vite replaces it. only keeps the parts it names, except drops
// them; a name also selects the parts named <name>:<anything>, so queue
// selects every group. A name that selects nothing wraps ErrUnknownPart.
func Plan(p *laravel.Project, cfg devconfig.Config, only, except []string) ([]Part, error) {
	parts, err := detect(p, cfg)
	if err != nil {
		return nil, err
	}

	return selectParts(parts, only, except)
}

// QueueConnection is the app's queue connection: queue.connection of
// laraveld.json, else the app's queue.default.
func QueueConnection(p *laravel.Project, cfg devconfig.Queue) string {
	return cmp.Or(cfg.Connection, p.ConfigString(QueueDefaultKey, ""))
}

// QueueGroups names every configured queue group in order, or the one
// DefaultQueueGroup when none is configured.
func QueueGroups(cfg devconfig.Queue) []string {
	if len(cfg.Groups) == 0 {
		return []string{DefaultQueueGroup}
	}

	return slices.Sorted(maps.Keys(cfg.Groups))
}

// QueuePartName is the name of the part running group.
func QueuePartName(group string) string {
	return QueueName + nameSeparator + group
}

// IsQueuePart says whether the part called name runs a queue group.
func IsQueuePart(name string) bool {
	return strings.HasPrefix(name, QueueName+nameSeparator)
}

// QueueGroup is the queue group called name: the configured one, or
// devconfig.DefaultGroup as DefaultQueueGroup when none is configured.
func QueueGroup(cfg devconfig.Queue, name string) (devconfig.Group, error) {
	if len(cfg.Groups) == 0 && name == DefaultQueueGroup {
		return devconfig.DefaultGroup(), nil
	}

	return cfg.Group(name)
}

func detect(p *laravel.Project, cfg devconfig.Config) ([]Part, error) {
	parts := []Part{builtIn(ServeName, Serve)}

	if queued(p, cfg.Queue) {
		for _, group := range QueueGroups(cfg.Queue) {
			part := builtIn(QueuePartName(group), Queue)
			part.Group = group
			parts = append(parts, part)
		}
	}

	hasWS, err := websockets(p, cfg.WS)
	if err != nil {
		return nil, err
	}

	if hasWS {
		parts = append(parts, builtIn(WSName, WS))
	}

	builtIns := len(parts)

	for _, name := range slices.Sorted(maps.Keys(cfg.Processes)) {
		if slices.ContainsFunc(parts[:builtIns], func(part Part) bool { return part.Name == name }) {
			return nil, fmt.Errorf("processes.%s %w", name, errDuplicatePart)
		}

		parts = append(parts, processPart(name, cfg.Processes[name]))
	}

	if _, replaced := cfg.Processes[ViteName]; replaced {
		return parts, nil
	}

	vite, found, err := viteProcess(os.DirFS(p.Root()))
	if err != nil {
		return nil, err
	}

	if found {
		parts = append(parts, processPart(ViteName, vite))
	}

	return parts, nil
}

func builtIn(name string, kind Kind) Part {
	return Part{Name: name, Kind: kind, Watch: true, Group: "", Process: devconfig.Process{}}
}

func processPart(name string, process devconfig.Process) Part {
	return Part{Name: name, Kind: Process, Watch: process.Watch, Group: "", Process: process}
}

func queued(p *laravel.Project, cfg devconfig.Queue) bool {
	name := QueueConnection(p, cfg)
	if name == "" {
		return false
	}

	return laravel.ScalarString(p.ConfigMap(queueConnectionsKey + name)[driverKey]) != syncDriver
}

func websockets(p *laravel.Project, cfg devconfig.WS) (bool, error) {
	_, _, err := ws.Detect(p, cfg, ws.Options{PHP: nil, Host: "", Port: 0, Debug: false})

	switch {
	case errors.Is(err, ws.ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("detect the websocket server: %w", err)
	default:
		return true, nil
	}
}

type packageManifest struct {
	Scripts map[string]string `json:"scripts"`
}

func viteProcess(app fs.FS) (devconfig.Process, bool, error) {
	raw, err := fs.ReadFile(app, packageJSON)
	if errors.Is(err, fs.ErrNotExist) {
		return devconfig.Process{}, false, nil
	}

	if err != nil {
		return devconfig.Process{}, false, fmt.Errorf("read %s: %w", packageJSON, err)
	}

	var manifest packageManifest

	err = json.Unmarshal(raw, &manifest)
	if err != nil {
		return devconfig.Process{}, false, fmt.Errorf("parse %s: %w", packageJSON, err)
	}

	if _, ok := manifest.Scripts[devScript]; !ok {
		return devconfig.Process{}, false, nil
	}

	return devconfig.Process{
		Run:   devconfig.Command{string(NodePackageManager(app)), runScript, devScript},
		Watch: false,
		Cwd:   "",
		Env:   nil,
	}, true, nil
}

func selectParts(parts []Part, only, except []string) ([]Part, error) {
	for _, name := range slices.Concat(only, except) {
		if !slices.ContainsFunc(parts, func(part Part) bool { return part.selectedBy(name) }) {
			return nil, fmt.Errorf("%w %q; parts: %s", ErrUnknownPart, name, strings.Join(Names(parts), ", "))
		}
	}

	return slices.DeleteFunc(parts, func(part Part) bool {
		return (len(only) > 0 && !part.selectedByAny(only)) || part.selectedByAny(except)
	}), nil
}

func (p Part) selectedBy(name string) bool {
	return p.Name == name || strings.HasPrefix(p.Name, name+nameSeparator)
}

func (p Part) selectedByAny(names []string) bool {
	return slices.ContainsFunc(names, p.selectedBy)
}

// Names are the names of parts, in order.
func Names(parts []Part) []string {
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = part.Name
	}

	return out
}
