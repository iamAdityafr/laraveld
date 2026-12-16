// Package watchtest builds watch values for tests.
package watchtest

import (
	"time"

	"github.com/stubbedev/laraveld/internal/watch"
)

// Batch is a batch of changes to paths.
func Batch(paths ...string) watch.Batch {
	return watch.Batch{Paths: paths, At: time.Time{}, Err: nil}
}
