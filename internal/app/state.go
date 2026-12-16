package app

import (
	"cmp"
	"context"
	"crypto/sha1" //nolint:gosec // hashes file-cache paths like Laravel's FileStore; not a security primitive
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	// stateDefaultQueue is Laravel's stock name for a connection's queue and
	// a queue's redis connection alike.
	stateDefaultQueue = "default"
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

func stateCache(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	store := argString(args, "store")
	if store == "" {
		store = proj.ConfigString("cache.default", proj.Env("CACHE_STORE", proj.Env("CACHE_DRIVER", driverFile)))
	}

	scfg := proj.ConfigMap("cache.stores." + store)

	driver := laravel.ScalarString(scfg[keyDriver])
	if driver == "" {
		driver = store
	}

	key := argString(args, "key")

	switch driver {
	case driverRedis:
		return cacheRedis(ctx, proj, store, scfg, key)
	case driverDatabase:
		return cacheDatabase(ctx, proj, store, scfg, key)
	case driverFile:
		return cacheFile(ctx, proj, store, scfg, key)
	default:
		return jsonResult(ctx, map[string]any{
			stateKeyStore: store, keyDriver: driver,
			keyNote: "live inspection supported for redis, database, file stores only",
		}), nil
	}
}

func cacheRedis(
	ctx context.Context,
	proj *laravel.Project,
	store string,
	scfg map[string]any,
	key string,
) (toolResult, error) {
	conn := cmp.Or(laravel.ScalarString(scfg[keyConnection]), stateDefaultName)
	target := dbconn.RedisTarget(proj, conn)
	prefix := proj.ConfigString("database.redis.options.prefix", "") +
		proj.ConfigString("cache.prefix", proj.Env("CACHE_PREFIX", ""))

	client, err := resp.Dial(ctx, target)
	if err != nil {
		return toolResult{}, err
	}
	defer func() { _ = client.Close() }()

	out := map[string]any{
		stateKeyStore: store, keyDriver: driverRedis, keyConnection: conn,
		"address": target.Addr, "db": target.DB, "key_prefix": prefix,
	}
	if key != "" {
		return jsonResult(ctx, redisCacheLookup(ctx, client, out, prefix, key)), nil
	}

	out["dbsize"], _ = client.Int(ctx, "DBSIZE")

	keys, err := client.Scan(ctx, prefix+"*", stateCacheSampleKeys)
	if err == nil {
		out["sample_keys"] = keys
	}

	return jsonResult(ctx, out), nil
}

// redisCacheLookup fills out with key's value, trying it with and without the
// cache prefix.
func redisCacheLookup(
	ctx context.Context,
	client *resp.Conn,
	out map[string]any,
	prefix, key string,
) map[string]any {
	for _, candidate := range []string{prefix + key, key} {
		val, found, err := client.Get(ctx, candidate)
		if err != nil || !found {
			continue
		}

		ttl, _ := client.Int(ctx, "TTL", candidate)
		out["key"], out["value"], out["ttl_seconds"], out["found"] = candidate, decodeMaybe(val), ttl, true

		return out
	}

	out["found"], out["tried"] = false, []string{prefix + key, key}

	return out
}

func cacheDatabase(
	ctx context.Context,
	proj *laravel.Project,
	store string,
	scfg map[string]any,
	key string,
) (toolResult, error) {
	table := cmp.Or(laravel.ScalarString(scfg[keyTable]), stateDefaultName)

	res, _, err := readTable(ctx, proj, laravel.ScalarString(scfg[keyConnection]), table, nil, stateCacheTableLimit)
	if err != nil {
		return toolResult{}, err
	}

	rows := filterRowsByCol(res, "key", key)

	return jsonResult(ctx, map[string]any{
		stateKeyStore: store, keyDriver: driverDatabase, keyTable: table,
		"matched": len(rows), "entries": rows,
	}), nil
}

func cacheFile(
	ctx context.Context,
	proj *laravel.Project,
	store string,
	scfg map[string]any,
	key string,
) (toolResult, error) {
	dir := cmp.Or(laravel.ScalarString(scfg[keyPath]), proj.Path("storage", "framework", "cache", "data"))

	out := map[string]any{stateKeyStore: store, keyDriver: driverFile, keyPath: dir}
	if key == "" {
		out["files"] = countFiles(dir)
		out[keyNote] = "pass a key to read its value"

		return jsonResult(ctx, out), nil
	}
	// FileStore path: sha1(prefix+key) chunked into /AA/BB/<hash>. The prefix the
	// store sees is version-dependent, so try with and without cache.prefix.
	prefix := proj.ConfigString("cache.prefix", proj.Env("CACHE_PREFIX", ""))
	for _, candidate := range []string{key, prefix + key} {
		path := fileCachePath(dir, candidate)

		raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the app's own file-cache entry is the point
		if err != nil {
			continue
		}

		body := string(raw)
		if len(body) >= fileCacheExpiryLen {
			body = body[fileCacheExpiryLen:]
		}

		out["key"], out[stateKeyFile], out["value"], out["found"] = candidate, path, body, true
		out[keyNote] = "value is PHP-serialized (returned raw)"

		return jsonResult(ctx, out), nil
	}

	out["found"] = false

	return jsonResult(ctx, out), nil
}

func fileCachePath(dir, key string) string {
	h := sha1Hex(key)

	return filepath.Join(dir, h[0:2], h[2:4], h)
}

// ── queue ────────────────────────────────────────────────────────────────────

func stateQueue(ctx context.Context, proj *laravel.Project, args map[string]any) (toolResult, error) {
	conn := argString(args, keyConnection)
	if conn == "" {
		conn = proj.ConfigString("queue.default", proj.Env("QUEUE_CONNECTION", driverSync))
	}

	qcfg := proj.ConfigMap("queue.connections." + conn)

	driver := laravel.ScalarString(qcfg[keyDriver])
	if driver == "" {
		driver = conn
	}

	names := queueNames(argString(args, keyQueue), qcfg)

	out := map[string]any{keyConnection: conn, keyDriver: driver}

	switch driver {
	case driverDatabase:
		queueDepths(ctx, proj, conn, names, out)
		queueSampleDatabase(ctx, proj, qcfg, names, out)
	case driverRedis:
		queueDepths(ctx, proj, conn, names, out)
		queueSampleRedis(ctx, proj, qcfg, names, out)
	case driverSync:
		out[keyNote] = "sync driver runs jobs inline; nothing is queued"
	default:
		// Other drivers (sqs, beanstalkd, …) have no live inspection; the
		// failed jobs below still apply.
	}

	// Failed jobs live in the database (failed_jobs) regardless of queue driver.
	failedConn := proj.ConfigString("queue.failed.database", "")

	res, total, err := readTable(ctx, proj, failedConn, "failed_jobs", nil, stateQueueSampleSize)
	if err == nil {
		out["failed"], out["failed_sample"] = total, decodePayloads(rowsToMaps(res), stateQueueSampleSize)
	}

	return jsonResult(ctx, out), nil
}

// queueNames splits the comma-separated queue argument, defaulting to the
// connection's own queue.
func queueNames(arg string, qcfg map[string]any) []string {
	var names []string

	for name := range strings.SplitSeq(arg, ",") {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			names = append(names, trimmed)
		}
	}

	if len(names) == 0 {
		return []string{cmp.Or(laravel.ScalarString(qcfg[keyQueue]), stateDefaultQueue)}
	}

	return names
}

// queueDepths adds the pending, reserved and delayed counts of each queue to
// out.
func queueDepths(ctx context.Context, proj *laravel.Project, conn string, names []string, out map[string]any) {
	connection, err := queue.LoadConnection(proj, conn)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()

		return
	}

	probe, err := queue.NewProbe(ctx, proj, connection)
	if err != nil {
		out[stateKeyDepthsError] = err.Error()

		return
	}
	defer func() { _ = probe.Close() }()

	depths, err := probe.Depths(ctx, names, time.Now())
	if err != nil {
		out[stateKeyDepthsError] = err.Error()

		return
	}

	out[stateKeyQueues] = depths
}

// queueSampleDatabase adds the first jobs of a database queue's table to out.
func queueSampleDatabase(
	ctx context.Context,
	proj *laravel.Project,
	qcfg map[string]any,
	names []string,
	out map[string]any,
) {
	table := cmp.Or(laravel.ScalarString(qcfg[keyTable]), queue.DefaultJobsTable)
	filter := &tableFilter{col: keyQueue, vals: names}

	res, _, err := readTable(
		ctx,
		proj,
		laravel.ScalarString(qcfg[keyConnection]),
		table,
		filter,
		stateQueueSampleSize,
	)
	if err != nil {
		out[stateKeySampleError] = err.Error()

		return
	}

	out[stateKeySample] = decodePayloads(rowsToMaps(res), stateQueueSampleSize)
}

// queueSampleRedis adds the head of each redis queue's ready list to out, read
// in one pipelined round trip.
func queueSampleRedis(
	ctx context.Context,
	proj *laravel.Project,
	qcfg map[string]any,
	names []string,
	out map[string]any,
) {
	target := dbconn.RedisTarget(proj, cmp.Or(laravel.ScalarString(qcfg[keyConnection]), stateDefaultQueue))
	keys := queue.NewRedisKeys(proj)
	last := strconv.Itoa(stateQueueSampleSize - 1)

	cmds := make([][]string, len(names))
	for i, name := range names {
		cmds[i] = []string{"LRANGE", keys.List(name), "0", last}
	}

	client, err := resp.Dial(ctx, target)
	if err != nil {
		out[stateKeySampleError] = err.Error()

		return
	}
	defer func() { _ = client.Close() }()

	replies, err := client.Do(ctx, cmds...)
	if err != nil {
		out[stateKeySampleError] = err.Error()

		return
	}

	sample := make([]map[string]any, 0, stateQueueSampleSize)

	for i, reply := range replies {
		items, _ := reply.Value.([]any)
		for _, item := range items {
			sample = append(sample, map[string]any{keyQueue: names[i], "payload": decodeMaybe(fmt.Sprint(item))})
		}
	}

	out[stateKeySample] = sample[:min(len(sample), stateQueueSampleSize)]
}

// ── shared table reads / decoding ────────────────────────────────────────────

// tableFilter narrows readTable to the rows whose column holds one of vals.
type tableFilter struct {
	col  string
	vals []string
}

// readTable returns up to limit rows of table, narrowed by filter when non-nil,
// along with how many rows match in total. Table and column names are
// validated against identRe, since they can't be bound as parameters.
func readTable(
	ctx context.Context,
	p *laravel.Project,
	conn, table string,
	filter *tableFilter,
	limit int,
) (*queryResult, int, error) {
	if filter != nil && !identRe.MatchString(filter.col) {
		return nil, 0, fmt.Errorf("%w column name %q", errStateUnsafeName, filter.col)
	}

	sqlDB, err := dbconn.OpenPinged(ctx, p, conn)
	if err != nil {
		return nil, 0, err
	}

	driver := sqlDB.Driver

	defer func() { _ = sqlDB.Close() }()

	table = sqlDB.Prefix + table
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
	rowsQuery := driver.Rebind("SELECT * FROM " + table + where + " LIMIT " + strconv.Itoa(limit))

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
	if len(rows) > limit {
		rows = rows[:limit]
	}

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
