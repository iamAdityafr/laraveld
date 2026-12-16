// Package queue measures a Laravel queue's backlog straight from its store, the
// way a freshly started worker would see it.
package queue

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
)

// Depth is one queue's backlog at an instant.
type Depth struct {
	Queue string `json:"queue"`
	// Pending can be picked up now: ready jobs, delayed jobs that are due,
	// and jobs whose reservation expired with their worker.
	Pending int64 `json:"pending"`
	// Reserved is being processed right now.
	Reserved int64 `json:"reserved"`
	// Delayed is scheduled for later and not due yet.
	Delayed int64 `json:"delayed"`
}

// Probe reads queue depths from one queue connection. It is not safe for
// concurrent use.
type Probe interface {
	// Depths returns one Depth per queue, in the order given; a queue with
	// no jobs reads as zeros.
	Depths(ctx context.Context, queues []string, now time.Time) ([]Depth, error)
	Close() error
}

// Queue drivers NewProbe supports, as config/queue.php names them.
const (
	driverRedis    = "redis"
	driverDatabase = "database"
)

const (
	keyDriver     = "driver"
	keyConnection = "connection"
	keyRetryAfter = "retry_after"
	// defaultRetryAfter is what Laravel's RedisQueue and DatabaseQueue use
	// when the connection sets no retry_after.
	defaultRetryAfter = 60 * time.Second
	// staleAfter is how long a reservation may count as work in flight. A
	// reservation older than that belongs to a worker that was killed, even
	// while a long retry_after keeps it from being retried.
	staleAfter = time.Hour
)

var (
	errUnsupportedDriver = errors.New("unsupported queue driver")
	errRetryAfter        = errors.New("retry_after is not a whole number of seconds")
)

// NewProbe returns the probe for queue connection's driver, as configured
// under queue.connections.<connection>. It connects lazily, on the first
// Depths call.
func NewProbe(ctx context.Context, p *laravel.Project, connection string) (Probe, error) {
	cfg := p.ConfigMap("queue.connections." + connection)
	driver := laravel.ScalarString(cfg[keyDriver])

	retryAfter, err := parseRetryAfter(cfg[keyRetryAfter])
	if err != nil {
		return nil, fmt.Errorf("queue connection %q: %w", connection, err)
	}

	cut := cutoffs{retryAfter: retryAfter, staleAfter: staleAfter}

	switch driver {
	case driverRedis:
		return newRedisProbe(p, laravel.ScalarString(cfg[keyConnection]), cut), nil
	case driverDatabase:
		return openDatabaseProbe(ctx, p, cfg, cut)
	default:
		return nil, fmt.Errorf(
			"queue connection %q: %w %q (supported: %s, %s)",
			connection, errUnsupportedDriver, driver, driverRedis, driverDatabase,
		)
	}
}

func parseRetryAfter(value any) (time.Duration, error) {
	raw := laravel.ScalarString(value)
	if raw == "" {
		return defaultRetryAfter, nil
	}

	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %q", errRetryAfter, raw)
	}

	return time.Duration(seconds) * time.Second, nil
}

// cutoffs splits reservations by age. A job reserved at or before
// expiredBy(now) has outlived retry_after: a worker would retry it, so it is
// pending. A job reserved after liveAfter(now) is in flight. A reservation in
// between is stale: its worker is presumed dead but the job is not retryable
// yet, so it counts as neither.
type cutoffs struct {
	retryAfter time.Duration
	staleAfter time.Duration
}

func (c cutoffs) expiredBy(now time.Time) int64 {
	return now.Add(-c.retryAfter).Unix()
}

func (c cutoffs) liveAfter(now time.Time) int64 {
	return max(c.expiredBy(now), now.Add(-c.staleAfter).Unix())
}

// depthsInOrder lays counts out in the order queues were asked for, with
// zeros for a queue counts has no entry for.
func depthsInOrder(queues []string, counts map[string]Depth) []Depth {
	out := make([]Depth, len(queues))
	for i, name := range queues {
		depth := counts[name]
		depth.Queue = name
		out[i] = depth
	}

	return out
}
