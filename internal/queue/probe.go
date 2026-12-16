// Package queue measures a Laravel queue's backlog straight from its store, the
// way a freshly started worker would see it.
package queue

import (
	"cmp"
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
	// NextDue is when the first delayed job becomes due; zero when nothing
	// is delayed or the driver cannot tell cheaply, as with the database.
	NextDue time.Time `json:"next_due,omitzero"`
}

// Probe reads queue depths from one queue connection. It is not safe for
// concurrent use.
type Probe interface {
	// Depths returns one Depth per queue, in the order given; a queue with
	// no jobs reads as zeros.
	Depths(ctx context.Context, queues []string, now time.Time) ([]Depth, error)
	Close() error
}

// Driver is a queue driver laraveld supports, as config/queue.php names it.
type Driver string

// The supported queue drivers.
const (
	DriverRedis    Driver = "redis"
	DriverDatabase Driver = "database"
)

const (
	keyDriver     = "driver"
	keyConnection = "connection"
	keyRetryAfter = "retry_after"
	keyQueue      = "queue"
	// defaultQueue is the queue Laravel pushes to when a connection names
	// none.
	defaultQueue = "default"
	// defaultRetryAfter is what Laravel's RedisQueue and DatabaseQueue use
	// when the connection sets no retry_after.
	defaultRetryAfter = 60 * time.Second
	// staleAfter is how long a reservation may count as work in flight. A
	// reservation older than that belongs to a worker that was killed, even
	// while a long retry_after keeps it from being retried.
	staleAfter = time.Hour
	// databaseMaxTime recycles database workers, so a worker started with
	// the queues that had jobs then is replaced by one that sees the queues
	// that have jobs now.
	databaseMaxTime Seconds = 60
)

var (
	errUnsupportedDriver = errors.New("unsupported queue driver")
	errRetryAfter        = errors.New("retry_after is not a whole number of seconds")
)

// driverSpec is everything that differs between drivers.
type driverSpec struct {
	open func(ctx context.Context, p *laravel.Project, conn Connection) (Probe, error)
	// defaultMaxTime is queue:work --max-time when a group sets none; zero
	// means no limit.
	defaultMaxTime Seconds
	// workerQueues picks the queues a new worker listens on from a group's
	// queues and their depths.
	workerQueues func(queues []string, depths []Depth) []string
	openWake     func(p *laravel.Project, conn Connection, queues []string, deps WakeDeps) *Wake
}

func specOf(driver Driver) (driverSpec, bool) {
	switch driver {
	case DriverRedis:
		return driverSpec{
			open:           openRedisProbe,
			defaultMaxTime: 0,
			workerQueues:   allQueues,
			openWake:       openRedisWake,
		}, true
	case DriverDatabase:
		return driverSpec{
			open:           openDatabaseProbe,
			defaultMaxTime: databaseMaxTime,
			workerQueues:   pendingQueues,
			openWake:       nil,
		}, true
	}

	return driverSpec{}, false
}

// Connection is a queue connection of the app, as configured under
// queue.connections.<name>, with a supported driver.
type Connection struct {
	name   string
	driver Driver
	queue  string
	config map[string]any
	cut    cutoffs
	spec   driverSpec
}

// LoadConnection reads queue.connections.<name> and checks that laraveld
// supports its driver.
func LoadConnection(p *laravel.Project, name string) (Connection, error) {
	cfg := p.ConfigMap("queue.connections." + name)
	driver := Driver(laravel.ScalarString(cfg[keyDriver]))

	spec, ok := specOf(driver)
	if !ok {
		return Connection{}, fmt.Errorf(
			"queue connection %q: %w %q (supported: %s, %s)",
			name, errUnsupportedDriver, driver, DriverRedis, DriverDatabase,
		)
	}

	retryAfter, err := parseRetryAfter(cfg[keyRetryAfter])
	if err != nil {
		return Connection{}, fmt.Errorf("queue connection %q: %w", name, err)
	}

	return Connection{
		name:   name,
		driver: driver,
		queue:  cmp.Or(laravel.ScalarString(cfg[keyQueue]), defaultQueue),
		config: cfg,
		cut:    cutoffs{retryAfter: retryAfter, staleAfter: staleAfter},
		spec:   spec,
	}, nil
}

// Name is the connection's key under queue.connections.
func (c Connection) Name() string { return c.name }

// Driver is the connection's queue driver.
func (c Connection) Driver() Driver { return c.driver }

// Queue is the queue the connection pushes to when a job names none.
func (c Connection) Queue() string { return c.queue }

// NewProbe returns the probe for conn's driver. A redis probe connects lazily,
// on the first Depths call.
func NewProbe(ctx context.Context, p *laravel.Project, conn Connection) (Probe, error) {
	return conn.spec.open(ctx, p, conn)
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
