package queue

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
)

const (
	keyTable = "table"
	// defaultJobsTable is the table Laravel's database queue uses when the
	// connection names none.
	defaultJobsTable = "jobs"
)

// DatabaseConnection is the database connection a database queue's table
// lives on; empty means the app's default connection.
func (c Connection) DatabaseConnection() string {
	return laravel.ScalarString(c.config[keyConnection])
}

// JobsTable is a database queue's table, without the connection's prefix.
func (c Connection) JobsTable() string {
	return cmp.Or(laravel.ScalarString(c.config[keyTable]), defaultJobsTable)
}

// queryCloser is the slice of a database handle the probe uses.
type queryCloser interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	Close() error
}

// databaseProbe counts the rows of Laravel's jobs table. Times are unix
// seconds, as Laravel stores available_at and reserved_at.
type databaseProbe struct {
	db     queryCloser
	driver dbconn.Driver
	table  string
	cut    cutoffs
}

func openDatabaseProbe(ctx context.Context, p *laravel.Project, conn Connection) (*databaseProbe, error) {
	handle, err := dbconn.Open(ctx, p, conn.DatabaseConnection())
	if err != nil {
		return nil, fmt.Errorf("open queue database: %w", err)
	}

	table := handle.Prefix + conn.JobsTable()

	return &databaseProbe{db: handle, driver: handle.Driver, table: table, cut: conn.cut}, nil
}

// Depths counts every queue in one statement, served by Laravel's
// jobs_queue_index on (queue).
func (d *databaseProbe) Depths(ctx context.Context, queues []string, now time.Time) ([]Depth, error) {
	if len(queues) == 0 {
		return []Depth{}, nil
	}

	args := make([]any, 0, len(queues)+depthQueryTimeArgs)
	args = append(args, now.Unix(), d.cut.expiredBy(now), d.cut.liveAfter(now), now.Unix())

	for _, queue := range queues {
		args = append(args, queue)
	}

	rows, err := d.db.QueryContext(ctx, depthQuery(d.driver, d.table, len(queues)), args...)
	if err != nil {
		return nil, fmt.Errorf("count jobs in %s: %w", d.table, err)
	}

	counts, err := scanDepths(rows)
	if err != nil {
		return nil, fmt.Errorf("count jobs in %s: %w", d.table, err)
	}

	return depthsInOrder(queues, counts), nil
}

// Close closes the database handle.
func (d *databaseProbe) Close() error {
	err := d.db.Close()
	if err != nil {
		return fmt.Errorf("close queue database: %w", err)
	}

	return nil
}

// depthQueryTimeArgs is how many time parameters precede the queue names in
// depthQuery: now, expiredBy, liveAfter, now.
const depthQueryTimeArgs = 4

// depthQuery counts, per queue, the rows a worker could take now (available
// and due, or reserved at or before expiredBy), the rows reserved after
// liveAfter, and the available rows not due yet.
func depthQuery(driver dbconn.Driver, table string, queues int) string {
	queue := driver.QuoteIdent("queue")
	reservedAt := driver.QuoteIdent("reserved_at")
	availableAt := driver.QuoteIdent("available_at")

	return driver.Rebind(
		"SELECT " + queue + "," +
			" COUNT(CASE WHEN (" + reservedAt + " IS NULL AND " + availableAt + " <= ?)" +
			" OR " + reservedAt + " <= ? THEN 1 END)," +
			" COUNT(CASE WHEN " + reservedAt + " > ? THEN 1 END)," +
			" COUNT(CASE WHEN " + reservedAt + " IS NULL AND " + availableAt + " > ? THEN 1 END)" +
			" FROM " + driver.QuoteIdent(table) +
			" WHERE " + queue + " IN (" + dbconn.Placeholders(queues) + ")" +
			" GROUP BY " + queue,
	)
}

func scanDepths(rows *sql.Rows) (map[string]Depth, error) {
	counts, err := readDepths(rows)
	closeErr := rows.Close()

	if err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
	}

	return counts, nil
}

func readDepths(rows *sql.Rows) (map[string]Depth, error) {
	counts := map[string]Depth{}

	for rows.Next() {
		var depth Depth

		err := rows.Scan(&depth.Queue, &depth.Pending, &depth.Reserved, &depth.Delayed)
		if err != nil {
			return nil, fmt.Errorf("scan queue depth: %w", err)
		}

		counts[depth.Queue] = depth
	}

	err := rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read queue depths: %w", err)
	}

	return counts, nil
}
