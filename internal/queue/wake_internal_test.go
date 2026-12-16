package queue

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/resp"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
)

const (
	testWait   = 5 * time.Second
	burstSize  = 10
	wakeFlags  = "Ex"
	wakeAlways = "AKE"
)

var watched = []string{testQueue, testHashTagged}

type fakeTimer struct {
	d    time.Duration
	fire chan time.Time
}

type fakeTimers struct {
	requests chan fakeTimer
}

func newFakeTimers() *fakeTimers {
	return &fakeTimers{requests: make(chan fakeTimer, burstSize)}
}

func (f *fakeTimers) timer(d time.Duration) (<-chan time.Time, func() bool) {
	ft := fakeTimer{d: d, fire: make(chan time.Time, 1)}
	f.requests <- ft

	return ft.fire, func() bool { return true }
}

func (f *fakeTimers) next(t *testing.T, want time.Duration) fakeTimer {
	t.Helper()

	select {
	case ft := <-f.requests:
		if ft.d != want {
			t.Fatalf("timer of %v, want %v", ft.d, want)
		}

		return ft
	case <-time.After(testWait):
		t.Fatalf("no timer of %v started", want)
	}

	return fakeTimer{}
}

type wakeRun struct {
	wake *Wake
	lost chan error
	done chan error
}

func startWake(t *testing.T, addr string, timer Timer) wakeRun {
	t.Helper()

	run := wakeRun{wake: nil, lost: make(chan error, burstSize), done: make(chan error, 1)}
	target := resp.Target{Addr: addr, Username: "", Password: "", DB: 0}
	deps := WakeDeps{Timer: timer, Lost: func(err error) { run.lost <- err }}
	run.wake = newWake(target, RedisKeys{prefix: testRedisPrefix}, append(slices.Clone(watched), testQueue), deps)

	ctx, cancel := context.WithCancel(t.Context())

	go func() { run.done <- run.wake.Run(ctx) }()

	t.Cleanup(func() {
		cancel()

		if err := <-run.done; err != nil && !errors.Is(err, ErrWakeUnavailable) {
			t.Errorf("Run after cancel = %v, want nil", err)
		}
	})

	return run
}

func subscribed(t *testing.T, srv *resptest.Server, timer Timer) wakeRun {
	t.Helper()

	srv.SetConfig(resptest.NotifyKeyspaceEvents, wakeFlags)

	run := startWake(t, srv.Addr(), timer)
	run.wantWake(t, watched)

	return run
}

func (r wakeRun) wantWake(t *testing.T, want []string) {
	t.Helper()

	select {
	case got := <-r.wake.Wakes():
		if !slices.Equal(got, want) {
			t.Fatalf("wake for %q, want %q", got, want)
		}
	case err := <-r.done:
		t.Fatalf("Run returned %v, want a wake for %q", err, want)
	case <-time.After(testWait):
		t.Fatalf("no wake, want one for %q", want)
	}
}

func (r wakeRun) wantNoWake(t *testing.T, within time.Duration) {
	t.Helper()

	select {
	case got := <-r.wake.Wakes():
		t.Fatalf("wake for %q, want none", got)
	case <-time.After(within):
	}
}

func TestWakeTurnsKeyspaceNotificationsOn(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	subscribed(t, srv, SystemTimer)

	if got, want := srv.Config(resptest.NotifyKeyspaceEvents), wakeFlags+keyspaceFlag+classFlags; got != want {
		t.Errorf("%s = %q, want %q", notifyKeyspaceEvents, got, want)
	}
}

func TestWakeLeavesSufficientFlagsAlone(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	srv.SetConfig(resptest.NotifyKeyspaceEvents, wakeAlways)
	srv.RefuseConfigSet()

	run := startWake(t, srv.Addr(), SystemTimer)
	run.wantWake(t, watched)

	if got := srv.Config(resptest.NotifyKeyspaceEvents); got != wakeAlways {
		t.Errorf("%s = %q, want it left at %q", notifyKeyspaceEvents, got, wakeAlways)
	}
}

func TestWakePushWakesItsQueueAfterTheWindow(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	timers := newFakeTimers()
	run := subscribed(t, srv, timers.timer)

	srv.RPush(redisList(testQueue), "job")
	timers.next(t, wakeCoalesce).fire <- time.Time{}
	run.wantWake(t, []string{testQueue})

	srv.ZAdd(redisList(testHashTagged)+redisDelayedSuffix, at(60), "later")
	timers.next(t, wakeCoalesce).fire <- time.Time{}
	run.wantWake(t, []string{testHashTagged})
}

func TestWakeIgnoresUnwatchedKeysAndEvents(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	srv.ZAdd(redisList(testQueue)+redisDelayedSuffix, at(60), "later")

	timers := newFakeTimers()
	run := subscribed(t, srv, timers.timer)

	srv.SetConfig(resptest.NotifyKeyspaceEvents, wakeAlways)
	srv.RPush(redisList(testOtherQueue), "job")
	srv.ZAdd(redisList(testQueue)+redisReservedSuffix, at(60), "in-flight")
	srv.RPush(testRedisPrefix+"cache", "value")
	srv.Del(redisList(testQueue) + redisDelayedSuffix)
	srv.RPush(redisList(testHashTagged), "job")

	timers.next(t, wakeCoalesce).fire <- time.Time{}
	run.wantWake(t, []string{testHashTagged})
}

func TestWakeCoalescesABurst(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	run := subscribed(t, srv, SystemTimer)

	for range burstSize {
		srv.RPush(redisList(testQueue), "job")
	}

	run.wantWake(t, []string{testQueue})
	run.wantNoWake(t, 2*wakeCoalesce)
}

func TestWakeUnavailableWhenConfigSetIsRefused(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	srv.RefuseConfigSet()

	run := startWake(t, srv.Addr(), SystemTimer)

	var err error

	select {
	case err = <-run.done:
		run.done <- err
	case <-time.After(testWait):
		t.Fatal("Run kept going after CONFIG SET was refused")
	}

	if !errors.Is(err, ErrWakeUnavailable) {
		t.Fatalf("Run = %v, want ErrWakeUnavailable", err)
	}

	msg := err.Error()
	if strings.Contains(msg, "\n") || !strings.Contains(msg, notifyKeyspaceEvents) || !strings.Contains(msg, keyspaceFlag+classFlags) {
		t.Errorf("message %q is not one line naming %s and %s", msg, notifyKeyspaceEvents, keyspaceFlag+classFlags)
	}

	if len(run.lost) != 0 || len(run.wake.Wakes()) != 0 {
		t.Errorf("refusal reported %d losses and %d wakes, want none", len(run.lost), len(run.wake.Wakes()))
	}
}

func TestWakeResubscribesAndWakesEveryQueueOnce(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	timers := newFakeTimers()
	run := subscribed(t, srv, timers.timer)

	srv.DropConnections()

	select {
	case <-run.lost:
	case <-time.After(testWait):
		t.Fatal("dropped subscription was not reported")
	}

	timers.next(t, wakeFirstBackoff).fire <- time.Time{}
	run.wantWake(t, watched)
	run.wantNoWake(t, wakeCoalesce)

	srv.RPush(redisList(testQueue), "job")
	timers.next(t, wakeCoalesce).fire <- time.Time{}
	run.wantWake(t, []string{testQueue})
}

func TestWakeBacksOffUpToThirtySeconds(t *testing.T) {
	t.Parallel()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr := listener.Addr().String()
	_ = listener.Close()

	timers := newFakeTimers()
	run := startWake(t, addr, timers.timer)

	for _, want := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		timers.next(t, want*time.Second).fire <- time.Time{}

		if len(run.lost) == 0 {
			t.Fatalf("failure before the %v backoff was not reported", want*time.Second)
		}

		<-run.lost
	}
}
