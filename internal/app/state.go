package app

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // hashes file-cache paths like Laravel's FileStore; not a security primitive
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/resp"
)

func sha1Hex(s string) string {
	h := sha1.Sum([]byte(s)) //nolint:gosec // file-cache path hashing, not security

	return hex.EncodeToString(h[:])
}

// state.go inspects live backend state: cache entries and queue/failed jobs,
// across the database, redis (via the built-in RESP client), and file backends.
// Connection/driver settings come from config/cache.php, config/queue.php and
// config/database.php (env-resolved), so it honors the `env` arg too — e.g.
// env=testing to look at the test database's queue.

var identRe = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// state tool kinds.
const (
	stateKindCache = "cache"
	stateKindQueue = keyQueue
)

const (
	// stateDefaultName is Laravel's stock name for the cache's redis
	// connection and database table alike.
	stateDefaultName = "cache"
	// stateKeyStore is the result key naming the inspected cache store.
	stateKeyStore = "store"
	// stateKeyFile is the result key naming a file-cache entry's path.
	stateKeyFile = "file"
	// stateCacheSampleKeys caps the key sample a redis cache overview lists.
	stateCacheSampleKeys = 50
	// stateCacheTableLimit caps the rows read from a database cache table.
	stateCacheTableLimit = 500
	// stateQueueSampleSize caps the waiting and failed jobs a queue shows.
	stateQueueSampleSize = 10
	// stateKeyQueues is the result key listing the inspected queues.
	stateKeyQueues = "queues"
	// stateKeyDepthsError is the result key for a failed backlog count.
	stateKeyDepthsError = "depths_error"
	// stateKeySample is the result key for the first waiting jobs.
	stateKeySample = "sample"
	// stateKeySampleError is the result key for a failed job sample.
	stateKeySampleError = "sample_error"
	// fileCacheExpiryLen is the length of the expiry timestamp that prefixes
	// every FileStore entry.
	fileCacheExpiryLen = 10
)

var errStateUnsafeName = errors.New("unsafe")

func state(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, argString(args, "env"))
	if err != nil {
		return toolResult{}, err
	}

	switch strings.ToLower(argString(args, "kind")) {
	case stateKindCache:
		return stateCache(ctx, proj, args)
	case stateKindQueue:
		return stateQueue(ctx, proj, args)
	default:
		return toolErrResult("Refused: `kind` is required (cache or queue)."), nil
	}
}

// ── cache ────────────────────────────────────────────────────────────────────

// cacheStore is one of config/cache.php's stores.
type cacheStore struct {
	name   string
	config map[string]any
}

func stateCache(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	name := argString(args, "store")
	if name == "" {
		name = proj.ConfigString("cache.default", proj.Env("CACHE_STORE", proj.Env("CACHE_DRIVER", string(cacheFile))))
	}

	store := cacheStore{name: name, config: proj.ConfigMap("cache.stores." + name)}
	driver := cacheDriver(cmp.Or(laravel.ScalarString(store.config[keyDriver]), name))
	key := argString(args, "key")

	switch driver {
	case cacheRedis:
		return stateCacheRedis(ctx, proj, store, key)
	case cacheDatabase:
		return stateCacheDatabase(ctx, proj, store, key)
	case cacheFile:
		return jsonResult(ctx, stateCacheFile(proj, store, key)), nil
	default:
		return jsonResult(ctx, map[string]any{
			stateKeyStore: name, keyDriver: driver,
			keyNote: "live inspection supported for redis, database, file stores only",
		}), nil
	}
}

// cachePrefix is the prefix Laravel's cache puts in front of every key.
func cachePrefix(proj *laravel.Project) string {
	return proj.ConfigString("cache.prefix", proj.Env("CACHE_PREFIX", ""))
}

func stateCacheRedis(ctx context.Context, proj *laravel.Project, store cacheStore, key string) (toolResult, error) {
	conn := cmp.Or(laravel.ScalarString(store.config[keyConnection]), stateDefaultName)
	target := dbconn.RedisTarget(proj, conn)
	prefix := dbconn.RedisPrefix(proj) + cachePrefix(proj)

	client, err := resp.Dial(ctx, target)
	if err != nil {
		return toolResult{}, fmt.Errorf("connect to the cache's redis: %w", err)
	}
	defer func() { _ = client.Close() }()

	out := map[string]any{
		stateKeyStore: store.name, keyDriver: cacheRedis, keyConnection: conn,
		"address": target.Addr, "db": target.DB, "key_prefix": prefix,
	}
	if key != "" {
		maps.Copy(out, redisCacheLookup(ctx, client, prefix, key))

		return jsonResult(ctx, out), nil
	}

	out["dbsize"], _ = client.Int(ctx, "DBSIZE")

	keys, err := client.Scan(ctx, resp.GlobEscape(prefix)+"*", stateCacheSampleKeys)
	if err == nil {
		out["sample_keys"] = keys
	}

	return jsonResult(ctx, out), nil
}

// redisCacheLookup is key's value, tried with and without the cache prefix.
func redisCacheLookup(ctx context.Context, client *resp.Conn, prefix, key string) map[string]any {
	candidates := []string{prefix + key, key}

	for _, candidate := range candidates {
		val, found, err := client.Get(ctx, candidate)
		if err != nil || !found {
			continue
		}

		ttl, _ := client.Int(ctx, "TTL", candidate)

		return map[string]any{"key": candidate, "value": decodeMaybe(val), "ttl_seconds": ttl, "found": true}
	}

	return map[string]any{"found": false, "tried": candidates}
}

func stateCacheDatabase(ctx context.Context, proj *laravel.Project, store cacheStore, key string) (toolResult, error) {
	table := cmp.Or(laravel.ScalarString(store.config[keyTable]), stateDefaultName)

	res, _, err := readTable(ctx, proj, tableRead{
		conn:   laravel.ScalarString(store.config[keyConnection]),
		table:  table,
		filter: nil,
		limit:  stateCacheTableLimit,
	})
	if err != nil {
		return toolResult{}, err
	}

	rows := filterRowsByCol(res, "key", key)

	return jsonResult(ctx, map[string]any{
		stateKeyStore: store.name, keyDriver: cacheDatabase, keyTable: table,
		"matched": len(rows), "entries": rows,
	}), nil
}

func stateCacheFile(proj *laravel.Project, store cacheStore, key string) map[string]any {
	dir := cmp.Or(laravel.ScalarString(store.config[keyPath]), proj.Path(storageDir, "framework", "cache", "data"))

	out := map[string]any{stateKeyStore: store.name, keyDriver: cacheFile, keyPath: dir}
	if key == "" {
		out["files"] = countFiles(dir)
		out[keyNote] = "pass a key to read its value"

		return out
	}
	// FileStore path: sha1(prefix+key) chunked into /AA/BB/<hash>. The prefix the
	// store sees is version-dependent, so try with and without cache.prefix.
	for _, candidate := range []string{key, cachePrefix(proj) + key} {
		path := fileCachePath(dir, candidate)

		raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the app's own file-cache entry is the point
		if err != nil {
			continue
		}

		out["key"], out[stateKeyFile], out["value"], out["found"] = candidate, path, string(
			raw[min(len(raw), fileCacheExpiryLen):],
		), true
		out[keyNote] = "value is PHP-serialized (returned raw)"

		return out
	}

	out["found"] = false

	return out
}

func fileCachePath(dir, key string) string {
	h := sha1Hex(key)

	return filepath.Join(dir, h[0:2], h[2:4], h)
}

// ── queue ────────────────────────────────────────────────────────────────────

func stateQueue(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	conn := queue.ConnectionName(proj, argString(args, keyConnection))
	driver := cmp.Or(queue.DriverOf(proj, conn), queue.Driver(conn))
	out := map[string]any{keyConnection: conn, keyDriver: driver}

	switch driver {
	case queue.DriverDatabase, queue.DriverRedis:
		maps.Copy(out, stateQueueJobs(ctx, proj, conn, argString(args, keyQueue)))
	case queue.DriverSync:
		out[keyNote] = "sync driver runs jobs inline; nothing is queued"
	default:
		// Other drivers (sqs, beanstalkd, …) have no live inspection; the
		// failed jobs below still apply.
	}

	// Failed jobs live in the database (failed_jobs) regardless of queue driver.
	res, total, err := readTable(ctx, proj, tableRead{
		conn:   proj.ConfigString("queue.failed.database", ""),
		table:  "failed_jobs",
		filter: nil,
		limit:  stateQueueSampleSize,
	})
	if err == nil {
		out["failed"], out["failed_sample"] = total, decodePayloads(rowsToMaps(res), stateQueueSampleSize)
	}

	return jsonResult(ctx, out), nil
}

// stateQueueJobs is the depths and the first waiting jobs of the queues named
// in arg, comma-separated; of the connection's own queue when arg names none.
func stateQueueJobs(ctx context.Context, proj *laravel.Project, name, arg string) map[string]any {
	conn, err := queue.LoadConnection(proj, name)
	if err != nil {
		return map[string]any{stateKeyDepthsError: err.Error()}
	}

	names := queueNames(arg, conn.Queue())
	out := map[string]any{}

	depths, err := queueDepths(ctx, proj, conn, names)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()
	} else {
		out[stateKeyQueues] = depths
	}

	sample, err := queueSample(ctx, proj, conn, names)
	if err != nil {
		out[stateKeySampleError] = err.Error()
	} else {
		out[stateKeySample] = sample
	}

	return out
}

// queueNames splits the comma-separated queue argument, defaulting to
// fallback.
func queueNames(arg, fallback string) []string {
	var names []string

	for name := range strings.SplitSeq(arg, ",") {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}

	if len(names) == 0 {
		return []string{fallback}
	}

	return names
}

// queueDepths is the pending, reserved and delayed counts of each queue.
func queueDepths(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]queue.Depth, error) {
	probe, err := queue.NewProbe(ctx, proj, conn)
	if err != nil {
		return nil, fmt.Errorf("open the queue probe: %w", err)
	}
	defer func() { _ = probe.Close() }()

	depths, err := probe.Depths(ctx, names, time.Now())
	if err != nil {
		return nil, fmt.Errorf("read the queue depths: %w", err)
	}

	return depths, nil
}

// queueSample is the first waiting jobs of the queues.
func queueSample(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	if conn.Driver() == queue.DriverRedis {
		return queueSampleRedis(ctx, proj, conn, names)
	}

	return queueSampleDatabase(ctx, proj, conn, names)
}

// queueSampleDatabase is the first jobs of a database queue's table.
func queueSampleDatabase(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	res, _, err := readTable(ctx, proj, tableRead{
		conn:   conn.DatabaseConnection(),
		table:  conn.JobsTable(),
		filter: &tableFilter{col: keyQueue, vals: names},
		limit:  stateQueueSampleSize,
	})
	if err != nil {
		return nil, err
	}

	return decodePayloads(rowsToMaps(res), stateQueueSampleSize), nil
}

// queueSampleRedis is the head of each redis queue's ready list, read in one
// pipelined round trip.
func queueSampleRedis(
	ctx context.Context,
	proj *laravel.Project,
	conn queue.Connection,
	names []string,
) ([]map[string]any, error) {
	keys := queue.NewRedisKeys(proj)
	last := strconv.Itoa(stateQueueSampleSize - 1)

	cmds := make([][]string, len(names))
	for i, name := range names {
		cmds[i] = []string{"LRANGE", keys.List(name), "0", last}
	}

	client, err := resp.Dial(ctx, conn.RedisTarget(proj))
	if err != nil {
		return nil, fmt.Errorf("connect to the queue's redis: %w", err)
	}
	defer func() { _ = client.Close() }()

	replies, err := client.Do(ctx, cmds...)
	if err != nil {
		return nil, fmt.Errorf("read the queue heads: %w", err)
	}

	sample := make([]map[string]any, 0, stateQueueSampleSize)

	for idx, reply := range replies {
		items, isList := reply.Value.([]any)
		if !isList {
			continue
		}

		for _, item := range items {
			sample = append(sample, map[string]any{keyQueue: names[idx], "payload": decodeMaybe(fmt.Sprint(item))})
		}
	}

	return sample[:min(len(sample), stateQueueSampleSize)], nil
}

// ── shared table reads / decoding ────────────────────────────────────────────

// tableFilter narrows readTable to the rows whose column holds one of vals.
type tableFilter struct {
	col  string
	vals []string
}

// tableRead is what readTable reads: up to limit rows of table on the
// database connection conn, narrowed by filter when it is not nil.
type tableRead struct {
	conn   string
	table  string
	filter *tableFilter
	limit  int
}

// readTable returns the rows read asks for, along with how many rows match in
// total. Table and column names are validated against identRe, since they
// can't be bound as parameters.
func readTable(ctx context.Context, proj *laravel.Project, read tableRead) (*queryResult, int, error) {
	filter := read.filter
	if filter != nil && !identRe.MatchString(filter.col) {
		return nil, 0, fmt.Errorf("%w column name %q", errStateUnsafeName, filter.col)
	}

	sqlDB, err := dbconn.OpenPinged(ctx, proj, read.conn)
	if err != nil {
		return nil, 0, fmt.Errorf("open the database: %w", err)
	}

	driver := sqlDB.Driver

	defer func() { _ = sqlDB.Close() }()

	table := sqlDB.Prefix + read.table
	if !identRe.MatchString(table) {
		return nil, 0, fmt.Errorf("%w table name %q", errStateUnsafeName, table)
	}

	var (
		where string
		args  []any
	)
	if filter != nil {
		where = " WHERE " + driver.QuoteIdent(filter.col) + " IN (" + dbconn.Placeholders(len(filter.vals)) + ")"

		for _, val := range filter.vals {
			args = append(args, val)
		}
	}

	var total int

	countQuery := driver.Rebind("SELECT COUNT(*) FROM " + table + where)

	err = sqlDB.QueryRowContext(ctx, countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("count rows in %s: %w", table, err)
	}

	// Every column: these are Laravel's own tables, whose columns vary by version.
	//nolint:unqueryvet // table is identRe-validated; the full row is what the state tool shows
	rowsQuery := driver.Rebind("SELECT * FROM " + table + where + " LIMIT " + strconv.Itoa(read.limit))

	res, err := queryRows(ctx, sqlDB, rowsQuery, args...)
	if err != nil {
		return nil, 0, err
	}

	return res, total, nil
}

func rowsToMaps(res *queryResult) []map[string]any {
	out := make([]map[string]any, 0, len(res.Rows))
	for _, row := range res.Rows {
		rowMap := make(map[string]any, len(res.Columns))
		for i, c := range res.Columns {
			if i < len(row) {
				rowMap[c] = row[i]
			}
		}

		out = append(out, rowMap)
	}

	return out
}

// filterRowsByCol returns the rows (as maps) whose named column contains needle
// (substring match; all rows when needle is empty).
func filterRowsByCol(res *queryResult, col, needle string) []map[string]any {
	var out []map[string]any

	for _, m := range rowsToMaps(res) {
		if needle == "" || strings.Contains(fmt.Sprint(m[col]), needle) {
			out = append(out, m)
		}
	}

	return out
}

// decodePayloads turns each row's JSON `payload` column into a nested object for
// readability, capping the count.
func decodePayloads(rows []map[string]any, limit int) []map[string]any {
	rows = rows[:min(len(rows), limit)]

	for _, m := range rows {
		if pv, ok := m["payload"]; ok {
			m["payload"] = decodeMaybe(fmt.Sprint(pv))
		}
	}

	return rows
}

// decodeMaybe parses raw as JSON when it looks like JSON, else returns it as is.
func decodeMaybe(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}

	var parsed any

	err := json.Unmarshal([]byte(trimmed), &parsed)
	if err == nil {
		return parsed
	}

	return raw
}

func countFiles(dir string) int {
	count := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			count++
		}

		return nil
	})

	return count
}
