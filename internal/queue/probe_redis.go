package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/laravel/dbconn"
	"github.com/stubbedev/laraveld/internal/resp"
)

const (
	defaultRedisConnection = "default"
	redisQueueKeyPrefix    = "queues:"
	redisDelayedSuffix     = ":delayed"
	redisReservedSuffix    = ":reserved"
	redisNegInf            = "-inf"
	redisPosInf            = "+inf"
	redisExclusive         = "("
	// redisCmdsPerQueue is how many counting commands redisCommands sends
	// for each queue.
	redisCmdsPerQueue = 5
)

var errRedisReply = errors.New("unexpected redis reply")

// redisProbe counts Laravel's three per-queue structures: the ready list
// queues:<q>, the delayed sorted set queues:<q>:delayed scored by the time a
// job becomes due, and the reserved sorted set queues:<q>:reserved scored by
// the time a reservation expires (reserved at + retry_after).
type redisProbe struct {
	target resp.Target
	keys   RedisKeys
	cut    cutoffs
	conn   *resp.Conn
}

// RedisKeys names a project's redis queue keys.
type RedisKeys struct {
	prefix string
}

// NewRedisKeys returns the key names under the project's
// database.redis.options.prefix, which Laravel's redis client puts in front
// of every key.
func NewRedisKeys(p *laravel.Project) RedisKeys {
	return RedisKeys{prefix: p.ConfigString("database.redis.options.prefix", "")}
}

// List is the full key of queue's ready list; the delayed and reserved sets
// share it as their stem. A hash-tagged name such as {default} is used as it
// is, as Laravel does.
func (k RedisKeys) List(queue string) string {
	return k.prefix + redisQueueKeyPrefix + queue
}

func openRedisProbe(_ context.Context, p *laravel.Project, conn Connection) (Probe, error) {
	redisConnection := cmp.Or(laravel.ScalarString(conn.config[keyConnection]), defaultRedisConnection)

	return &redisProbe{
		target: dbconn.RedisTarget(p, redisConnection),
		keys:   NewRedisKeys(p),
		cut:    conn.cut,
		conn:   nil,
	}, nil
}

// Depths sends every queue's counts in one MULTI/EXEC transaction, pipelined
// in a single round trip, so all numbers come from one instant of the store.
func (r *redisProbe) Depths(ctx context.Context, queues []string, now time.Time) ([]Depth, error) {
	if len(queues) == 0 {
		return []Depth{}, nil
	}

	replies, err := r.do(ctx, redisCommands(r.keys, queues, r.cut, now))
	if err != nil {
		return nil, fmt.Errorf("read redis queue depths (%s): %w", r.target.Addr, err)
	}

	return redisDepths(queues, replies)
}

// Close closes the connection, if one is open.
func (r *redisProbe) Close() error {
	if r.conn == nil {
		return nil
	}

	err := r.conn.Close()
	r.conn = nil

	return err
}

// do runs cmds on the open connection, dialing when there is none. A broken
// connection is replaced once.
func (r *redisProbe) do(ctx context.Context, cmds [][]string) ([]resp.Reply, error) {
	var stale error

	if r.conn != nil {
		replies, err := r.conn.Do(ctx, cmds...)
		if err == nil {
			return replies, nil
		}

		stale = errors.Join(err, r.Close())
	}

	conn, err := resp.Dial(ctx, r.target)
	if err != nil {
		return nil, errors.Join(stale, err)
	}

	replies, err := conn.Do(ctx, cmds...)
	if err != nil {
		return nil, errors.Join(stale, err, conn.Close())
	}

	r.conn = conn

	return replies, nil
}

// redisCommands builds MULTI, five counts per queue, EXEC. Per queue:
//
//	LLEN   <list>                                  ready
//	ZCOUNT <list>:delayed  -inf  <now>             due (Laravel migrates score <= now)
//	ZCOUNT <list>:delayed  (<now> +inf             not due yet
//	ZCOUNT <list>:reserved -inf  <now>             reservation expired: retried, so pending
//	ZCOUNT <list>:reserved (<live> +inf            in flight
//
// where live is liveAfter(now) + retry_after in score terms. Every band is
// counted directly, so no number is a difference of two reads.
func redisCommands(keys RedisKeys, queues []string, cut cutoffs, now time.Time) [][]string {
	nowScore := strconv.FormatInt(now.Unix(), 10)
	liveScore := strconv.FormatInt(cut.liveAfter(now)+int64(cut.retryAfter/time.Second), 10)

	cmds := make([][]string, 0, len(queues)*redisCmdsPerQueue+2)
	cmds = append(cmds, []string{"MULTI"})

	for _, queue := range queues {
		list := keys.List(queue)
		delayed, reserved := list+redisDelayedSuffix, list+redisReservedSuffix

		cmds = append(cmds,
			[]string{"LLEN", list},
			[]string{"ZCOUNT", delayed, redisNegInf, nowScore},
			[]string{"ZCOUNT", delayed, redisExclusive + nowScore, redisPosInf},
			[]string{"ZCOUNT", reserved, redisNegInf, nowScore},
			[]string{"ZCOUNT", reserved, redisExclusive + liveScore, redisPosInf},
		)
	}

	return append(cmds, []string{"EXEC"})
}

// redisDepths reads the replies to redisCommands.
func redisDepths(queues []string, replies []resp.Reply) ([]Depth, error) {
	for _, reply := range replies {
		if reply.Err != nil {
			return nil, reply.Err
		}
	}

	counts, ok := replies[len(replies)-1].Value.([]any)
	if !ok || len(counts) != len(queues)*redisCmdsPerQueue {
		return nil, fmt.Errorf("%w to EXEC: %v", errRedisReply, replies[len(replies)-1].Value)
	}

	nums := make([]int64, len(counts))
	for i, count := range counts {
		num, isInt := count.(int64)
		if !isInt {
			return nil, fmt.Errorf("%w %v, want an integer", errRedisReply, count)
		}

		nums[i] = num
	}

	out := make([]Depth, len(queues))
	for i, queue := range queues {
		n := nums[i*redisCmdsPerQueue : (i+1)*redisCmdsPerQueue]
		out[i] = Depth{Queue: queue, Pending: n[0] + n[1] + n[3], Reserved: n[4], Delayed: n[2]}
	}

	return out, nil
}
