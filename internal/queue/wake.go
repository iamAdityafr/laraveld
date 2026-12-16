package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/resp"
)

const (
	// WakeIdlePoll is how often an idle group reads its backlog while a Wake
	// watches its queues. The poll stays as a safety net for pushes made
	// while the subscription was down.
	WakeIdlePoll          = 30 * time.Second
	wakeCoalesce          = 200 * time.Millisecond
	wakeFirstBackoff      = time.Second
	wakeMaxBackoff        = 30 * time.Second
	notifyKeyspaceEvents  = "notify-keyspace-events"
	keyspaceFlag          = "K"
	classFlags            = "lz"
	allClassesFlag        = "A"
	cmdConfig             = "CONFIG"
	configGet             = "GET"
	configSet             = "SET"
	configPairLen         = 2
	keyspaceChannelFormat = "__keyspace@%d__:"
)

var (
	// ErrWakeUnavailable reports that the server does not announce pushes
	// and refuses to be told to: polling alone has to notice new jobs.
	ErrWakeUnavailable = errors.New("redis keyspace notifications unavailable")
	errConfigReply     = errors.New("unexpected CONFIG GET reply")
	errListened        = errors.New("redis subscription lost")
)

var pushEvents = []string{"rpush", "lpush", "zadd"}

// Timer starts a timer that fires once after d; the returned func stops it.
type Timer func(d time.Duration) (<-chan time.Time, func() bool)

// SystemTimer is Timer on the wall clock.
func SystemTimer(d time.Duration) (<-chan time.Time, func() bool) {
	t := time.NewTimer(d)

	return t.C, t.Stop
}

// WakeDeps are a Wake's effects.
type WakeDeps struct {
	// Timer times the coalescing window and the reconnect backoff.
	Timer Timer
	// Lost is told why the subscription was lost or could not be made,
	// before each wait to subscribe again.
	Lost func(error)
}

// Wake announces pushes to a set of redis queues as they happen, from the
// server's keyspace notifications, so a caller polls when there is work
// rather than on a fixed beat.
type Wake struct {
	target    resp.Target
	pattern   string
	queues    []string
	byChannel map[string]int
	deps      WakeDeps
	wakes     chan []string
}

// NewWake returns the wake source for queues of conn, or false when conn's
// driver does not announce pushes.
func NewWake(p *laravel.Project, conn Connection, queues []string, deps WakeDeps) (*Wake, bool) {
	if conn.spec.openWake == nil {
		return nil, false
	}

	return conn.spec.openWake(p, conn, queues, deps), true
}

func openRedisWake(p *laravel.Project, conn Connection, queues []string, deps WakeDeps) *Wake {
	return newWake(redisTarget(p, conn), NewRedisKeys(p), queues, deps)
}

func newWake(target resp.Target, keys RedisKeys, queues []string, deps WakeDeps) *Wake {
	channel := fmt.Sprintf(keyspaceChannelFormat, target.DB)
	unique := make([]string, 0, len(queues))
	byChannel := make(map[string]int, 2*len(queues))

	for _, queue := range queues {
		if slices.Contains(unique, queue) {
			continue
		}

		byChannel[channel+keys.List(queue)] = len(unique)
		byChannel[channel+keys.Delayed(queue)] = len(unique)
		unique = append(unique, queue)
	}

	return &Wake{
		target:    target,
		pattern:   channel + keys.ListPattern(),
		queues:    unique,
		byChannel: byChannel,
		deps:      deps,
		wakes:     make(chan []string, 1),
	}
}

// Wakes delivers the queues that received jobs, in the order they were
// given, at most once per coalescing window. Every queue is delivered each
// time the subscription is made, since a push made before it went unseen.
// Wakes that the receiver has not taken yet merge, so a slow receiver never
// holds up the subscription.
func (w *Wake) Wakes() <-chan []string { return w.wakes }

// Run turns keyspace notifications on where the server allows it, subscribes,
// and delivers wakes until ctx ends; then it returns nil. A lost subscription
// is made again after a backoff from one second, doubling to thirty. When the
// server refuses to turn the notifications on, Run returns an error wrapping
// ErrWakeUnavailable whose message names the setting to enable.
func (w *Wake) Run(ctx context.Context) error {
	backoff := wakeFirstBackoff

	for {
		err := w.subscribe(ctx)
		if errors.Is(err, ErrWakeUnavailable) {
			return err
		}

		if ctx.Err() != nil {
			return nil
		}

		if errors.Is(err, errListened) {
			backoff = wakeFirstBackoff
		}

		w.deps.Lost(err)

		fired, stop := w.deps.Timer(backoff)

		select {
		case <-ctx.Done():
			stop()

			return nil
		case <-fired:
		}

		backoff = min(2*backoff, wakeMaxBackoff)
	}
}

func (w *Wake) subscribe(ctx context.Context) error {
	err := w.enableNotifications(ctx)
	if err != nil {
		return err
	}

	sub, err := resp.PSubscribe(ctx, w.target, w.pattern)
	if err != nil {
		return err
	}

	w.publish(w.queues)

	err = w.listen(ctx, sub)

	return errors.Join(fmt.Errorf("%w (%s): %w", errListened, w.target.Addr, err), sub.Close())
}

func (w *Wake) listen(ctx context.Context, sub *resp.Subscription) error {
	ctx, cancel := context.WithCancel(ctx)

	var receiving sync.WaitGroup

	defer receiving.Wait()
	defer cancel()

	messages := make(chan resp.Message)
	failed := make(chan error, 1)

	receiving.Go(func() {
		for {
			msg, err := sub.Receive(ctx)
			if err != nil {
				failed <- err

				return
			}

			select {
			case messages <- msg:
			case <-ctx.Done():
				return
			}
		}
	})

	pushed := make([]bool, len(w.queues))

	var window <-chan time.Time

	stop := func() bool { return false }
	defer func() { stop() }()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-failed:
			w.publish(w.selected(pushed))

			return err
		case msg := <-messages:
			queue, watched := w.byChannel[msg.Channel]
			if !watched || !slices.Contains(pushEvents, msg.Payload) {
				continue
			}

			pushed[queue] = true

			if window == nil {
				window, stop = w.deps.Timer(wakeCoalesce)
			}
		case <-window:
			w.publish(w.selected(pushed))
			clear(pushed)

			window = nil
		}
	}
}

func (w *Wake) selected(pushed []bool) []string {
	out := make([]string, 0, len(w.queues))

	for i, queue := range w.queues {
		if pushed[i] {
			out = append(out, queue)
		}
	}

	return out
}

func (w *Wake) publish(queues []string) {
	if len(queues) == 0 {
		return
	}

	for {
		select {
		case w.wakes <- queues:
			return
		default:
		}

		select {
		case waiting := <-w.wakes:
			queues = slices.DeleteFunc(slices.Clone(w.queues), func(queue string) bool {
				return !slices.Contains(queues, queue) && !slices.Contains(waiting, queue)
			})
		default:
		}
	}
}

func (w *Wake) enableNotifications(ctx context.Context) (err error) {
	conn, err := resp.Dial(ctx, w.target)
	if err != nil {
		return err
	}

	defer func() { err = errors.Join(err, conn.Close()) }()

	reply, err := conn.Cmd(ctx, cmdConfig, configGet, notifyKeyspaceEvents)
	if err != nil {
		return w.configFailed(configGet, err)
	}

	current, err := configValue(reply)
	if err != nil {
		return fmt.Errorf("read %s (%s): %w", notifyKeyspaceEvents, w.target.Addr, err)
	}

	missing := missingFlags(current)
	if missing == "" {
		return nil
	}

	_, err = conn.Cmd(ctx, cmdConfig, configSet, notifyKeyspaceEvents, current+missing)
	if err != nil {
		return w.configFailed(configSet, err)
	}

	return nil
}

func (w *Wake) configFailed(subcommand string, err error) error {
	var refused *resp.ReplyError
	if !errors.As(err, &refused) {
		return fmt.Errorf("%s %s %s (%s): %w", cmdConfig, subcommand, notifyKeyspaceEvents, w.target.Addr, err)
	}

	return fmt.Errorf("%w: %s %s refused (%w); set %s to include %q on %s to start workers as jobs are pushed",
		ErrWakeUnavailable, cmdConfig, subcommand, err,
		notifyKeyspaceEvents, keyspaceFlag+classFlags, w.target.Addr)
}

func configValue(reply any) (string, error) {
	pair, ok := reply.([]any)
	if !ok || len(pair) != configPairLen {
		return "", fmt.Errorf("%w: %v", errConfigReply, reply)
	}

	value, ok := pair[1].(string)
	if !ok {
		return "", fmt.Errorf("%w: %v", errConfigReply, reply)
	}

	return value, nil
}

func missingFlags(current string) string {
	var missing strings.Builder

	if !strings.Contains(current, keyspaceFlag) {
		missing.WriteString(keyspaceFlag)
	}

	if strings.Contains(current, allClassesFlag) {
		return missing.String()
	}

	for _, flag := range classFlags {
		if !strings.ContainsRune(current, flag) {
			missing.WriteRune(flag)
		}
	}

	return missing.String()
}
