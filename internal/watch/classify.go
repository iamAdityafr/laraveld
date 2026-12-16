package watch

import "strings"

// Kind is what a batch of changed paths asks of a running app, ordered from
// weakest to strongest.
type Kind int

const (
	// Code is a change to application code: a worker reload is enough.
	Code Kind = iota
	// Env is a change to .env or a .env.* file.
	Env
	// Dependencies is a change to composer.lock.
	Dependencies
)

const (
	envFile      = ".env"
	composerLock = "composer.lock"
)

// Classify returns the strongest Kind among paths, which are relative to the
// app root as in Batch.Paths. An empty list is Code.
func Classify(paths []string) Kind {
	strongest := Code
	for _, p := range paths {
		strongest = max(strongest, classifyPath(p))
	}

	return strongest
}

func classifyPath(p string) Kind {
	switch {
	case p == composerLock:
		return Dependencies
	case p == envFile || strings.HasPrefix(p, envFile+"."):
		return Env
	default:
		return Code
	}
}
