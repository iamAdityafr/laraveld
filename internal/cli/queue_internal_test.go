package cli

import (
	"encoding/json"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const (
	testQueuePoll   = 50 * time.Millisecond
	testJobs        = 25
	testMaxWorkers  = 3
	testRedisList   = "queues:" + adHocGroup
	testWorkerEcho  = `echo "$LARAVELD $*"; exec sleep 300`
	testWorkerName  = "worker"
	testRedisConfig = "redis"
)

type queueEvent struct {
	Event   queue.EventKind `json:"event"`
	Workers *int            `json:"workers"`
	Pending int64           `json:"pending"`
}

func queueApp(t *testing.T, redisPort string) string {
	t.Helper()

	root, _ := laravelApp(t)

	testfs.Mkdir(t, filepath.Join(root, "config"))
	testfs.Write(t, filepath.Join(root, "config", "queue.php"),
		`<?php return ['default' => '`+testRedisConfig+`', 'connections' => ['`+testRedisConfig+
			`' => ['driver' => 'redis', 'connection' => 'default', 'queue' => '`+adHocGroup+`']]];`)
	testfs.Write(t, filepath.Join(root, "config", "database.php"),
		`<?php return ['redis' => ['default' => ['host' => '127.0.0.1', 'port' => '`+redisPort+`']]];`)

	worker, err := json.Marshal(devconfig.Command{"sh", "-c", testWorkerEcho, testWorkerName})
	if err != nil {
		t.Fatal(err)
	}

	testfs.Write(t, filepath.Join(root, devconfig.FileName), `{"queue": {"worker": `+string(worker)+`, "groups": {
		"`+adHocGroup+`": {"max": `+strconv.Itoa(testMaxWorkers)+`, "jobs_per_worker": 10, "poll": "`+
		testQueuePoll.String()+`", "cooldown": 2},
		"mail": {"queues": ["mail"]}}}}`)

	return root
}

func (r *liveRun) queueEvent() queueEvent {
	r.t.Helper()

	var event queueEvent

	line := r.line()

	err := json.Unmarshal([]byte(line), &event)
	if err != nil {
		r.t.Fatalf("stdout line %q is not a queue event: %v", line, err)
	}

	return event
}

func (r *liveRun) untilStatus(done func(queueEvent) bool) map[queue.EventKind]int {
	r.t.Helper()

	counts := map[queue.EventKind]int{}

	for {
		event := r.queueEvent()
		counts[event.Event]++

		if event.Event == queue.EventStatus && done(event) {
			return counts
		}
	}
}

func TestQueueScalesUpToTheBacklogAndDrainsToZero(t *testing.T) {
	t.Parallel()

	srv := resptest.Start(t)
	srv.RPush(testRedisList, slices.Repeat([]string{"{}"}, testJobs)...)

	root := queueApp(t, srv.Port())
	live := startRun(t, "-C", root, "--json", queueName, adHocGroup, "--"+noWatchFlag, testGrace)

	up := live.untilStatus(func(e queueEvent) bool { return *e.Workers == testMaxWorkers && e.Pending == testJobs })
	if up[queue.EventWorkerStarted] != testMaxWorkers {
		t.Fatalf("events up to %d workers: %v", testMaxWorkers, up)
	}

	srv.Del(testRedisList)

	down := live.untilStatus(func(e queueEvent) bool { return *e.Workers == 0 })
	if down[queue.EventWorkerDraining] != testMaxWorkers || down[queue.EventWorkerExited] != testMaxWorkers ||
		down[queue.EventWorkerStarted] != 0 {
		t.Fatalf("events down to 0 workers: %v", down)
	}

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	_, marker, _ := strings.Cut(childMarker, "=")
	if want := marker + " queue:work " + testRedisConfig + " --queue=" + adHocGroup + " "; !strings.Contains(
		live.stderr.String(), want) {
		t.Fatalf("stderr %q has no worker started as %q", live.stderr, want)
	}
}

func TestQueueReportsAProbeErrorOnce(t *testing.T) {
	t.Parallel()

	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	_, port, _ := net.SplitHostPort(listener.Addr().String())

	err = listener.Close()
	if err != nil {
		t.Fatal(err)
	}

	live := startRun(t, "-C", queueApp(t, port), queueName, adHocGroup, "--"+noWatchFlag, testGrace)

	deadline := time.Now().Add(runTimeout)
	for !strings.Contains(live.stderr.String(), port) {
		if time.Now().After(deadline) {
			t.Fatalf("stderr %q does not report the probe error", live.stderr)
		}

		time.Sleep(pollEvery)
	}

	time.Sleep(5 * testQueuePoll)

	if exit := live.stop(); exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr: %s", exit, exitOK, live.stderr)
	}

	if got := strings.Count(live.stderr.String(), statusPrefix+queueName+": "); got != 1 {
		t.Fatalf("stderr reports the probe error %d times, want once: %s", got, live.stderr)
	}
}

func TestQueueUnknownGroupIsNotFound(t *testing.T) {
	t.Parallel()

	got, _ := runFake(t, "-C", queueApp(t, "1"), queueName, "nope")
	if got.exit != exitNotFound {
		t.Fatalf("exit = %d, want %d; stderr = %s", got.exit, exitNotFound, got.stderr)
	}

	for _, name := range []string{"nope", adHocGroup, "mail"} {
		if !strings.Contains(got.stderr, name) {
			t.Errorf("stderr %q does not name %s", got.stderr, name)
		}
	}
}

func TestQueueUsageErrors(t *testing.T) {
	t.Parallel()

	root := queueApp(t, "1")

	for _, args := range [][]string{
		{queueName, adHocGroup, "--" + maxFlag, "2"},
		{queueName, "--" + graceFlag + "=-1s"},
		{queueName, "--" + maxFlag, "0"},
		{queueName, "--" + minFlag, "2", "--" + maxFlag, "1"},
	} {
		got, _ := runFake(t, append([]string{"-C", root}, args...)...)
		if got.exit != exitUsage {
			t.Errorf("%v: exit = %d, want %d; stderr = %s", args, got.exit, exitUsage, got.stderr)
		}
	}
}

func TestSelectGroups(t *testing.T) {
	t.Parallel()

	names := func(groups []namedGroup) []string {
		out := make([]string, len(groups))
		for i, group := range groups {
			out[i] = group.name
		}

		return out
	}

	none := devconfig.Queue{Connection: "", Worker: nil, Wake: false, Groups: nil}

	got, err := selectGroups(nil, none)
	if err != nil || !slices.Equal(names(got), []string{adHocGroup}) || got[0].cfg.Max != devconfig.DefaultGroup().Max {
		t.Fatalf("no groups configured: %v, %v; want the default group", got, err)
	}

	configured := none
	configured.Groups = map[string]devconfig.Group{"mail": devconfig.DefaultGroup(), "bulk": devconfig.DefaultGroup()}

	got, err = selectGroups(nil, configured)
	if err != nil || !slices.Equal(names(got), []string{"bulk", "mail"}) {
		t.Fatalf("all configured: %v, %v; want bulk and mail", names(got), err)
	}

	got, err = selectGroups([]string{"mail", "mail"}, configured)
	if err != nil || !slices.Equal(names(got), []string{"mail"}) {
		t.Fatalf("mail twice: %v, %v; want mail once", names(got), err)
	}
}
