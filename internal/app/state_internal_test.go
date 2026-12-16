package app

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/queue"
	"github.com/stubbedev/laraveld/internal/resp/resptest"
	"github.com/stubbedev/laraveld/internal/testfs"
)

func TestStateQueueCountsDueDelayedRedisJobAsPending(t *testing.T) {
	t.Parallel()

	const queueName = "default"

	srv := resptest.Start(t)
	srv.ZAdd("queues:"+queueName+":delayed", float64(time.Now().Add(-time.Minute).Unix()), `{"job":"due"}`)

	dir := t.TempDir()
	testfs.Mkdir(t, filepath.Join(dir, "config"))
	testfs.Write(t, filepath.Join(dir, "config", "queue.php"), `<?php return ['connections' => [
    'redis' => ['driver' => 'redis', 'connection' => 'default', 'queue' => 'default'],
]];`)
	testfs.Write(t, filepath.Join(dir, "config", "database.php"), `<?php return ['redis' => [
    'default' => ['host' => '127.0.0.1', 'port' => '`+srv.Port()+`'],
]];`)

	proj := laravel.New(dir, laravel.Options{EnvName: "", PHP: nil, Cache: nil})

	res, err := stateQueue(
		ctxWithFormat(t.Context(), formatJSON),
		proj,
		map[string]any{keyConnection: string(queue.DriverRedis)},
	)
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Queues []queue.Depth `json:"queues"`
	}

	err = json.Unmarshal([]byte(res.Content[0].Text), &out)
	if err != nil {
		t.Fatalf("decode %s: %v", res.Content[0].Text, err)
	}

	want := queue.Depth{Queue: queueName, Pending: 1, Reserved: 0, Delayed: 0, NextDue: time.Time{}}
	if len(out.Queues) != 1 || out.Queues[0] != want {
		t.Errorf("queues = %+v, want [%+v]\n%s", out.Queues, want, res.Content[0].Text)
	}
}
