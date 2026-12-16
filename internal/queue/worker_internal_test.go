//go:build unix

package queue

import (
	"slices"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/devconfig"
)

const (
	godebugAsyncPreemptOff = godebugKey + "=" + asyncPreemptOffSetting
	testPath               = "PATH=/usr/bin"
)

func TestWorkerEnvGodebugRule(t *testing.T) {
	t.Parallel()

	frankenPHP := []string{"/usr/local/bin/" + frankenPHPBinary, "php-cli", "artisan"}

	cases := []struct {
		name    string
		command []string
		environ []string
		want    []string
	}{
		{
			name:    "plain php is left alone",
			command: []string{"php", "artisan"},
			environ: []string{testPath},
			want:    []string{testPath},
		},
		{
			name:    "frankenphp without GODEBUG gets it",
			command: frankenPHP,
			environ: []string{testPath},
			want:    []string{testPath, godebugAsyncPreemptOff},
		},
		{
			name:    "appended to an unrelated setting",
			command: frankenPHP,
			environ: []string{"GODEBUG=madvdontneed=1", testPath},
			want:    []string{"GODEBUG=madvdontneed=1," + asyncPreemptOffSetting, testPath},
		},
		{
			name:    "an empty GODEBUG gets the setting alone",
			command: frankenPHP,
			environ: []string{"GODEBUG="},
			want:    []string{godebugAsyncPreemptOff},
		},
		{
			name:    "left alone when asyncpreemptoff is set",
			command: frankenPHP,
			environ: []string{"GODEBUG=madvdontneed=1,asyncpreemptoff=0"},
			want:    []string{"GODEBUG=madvdontneed=1,asyncpreemptoff=0"},
		},
		{
			name:    "the last GODEBUG is the one that counts",
			command: frankenPHP,
			environ: []string{"GODEBUG=asyncpreemptoff=0", "GODEBUG=x=1"},
			want:    []string{"GODEBUG=asyncpreemptoff=0", "GODEBUG=x=1," + asyncPreemptOffSetting},
		},
	}

	for _, tc := range cases {
		environ := slices.Clone(tc.environ)
		workers := Workers{Command: tc.command, Connection: testConnection(DriverRedis), EnvName: ""}

		got := workers.Env(environ)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: Env(%q) = %q, want %q", tc.name, tc.environ, got, tc.want)
		}

		if !slices.Equal(environ, tc.environ) {
			t.Errorf("%s: Env modified its input to %q", tc.name, environ)
		}
	}
}

func TestWorkerArgv(t *testing.T) {
	t.Parallel()

	depths := []Depth{
		{Queue: "high", Pending: 0, Reserved: 2, Delayed: 0, NextDue: time.Time{}},
		{Queue: "default", Pending: 4, Reserved: 0, Delayed: 0, NextDue: time.Time{}},
		{Queue: "low", Pending: 1, Reserved: 0, Delayed: 3, NextDue: time.Time{}},
	}
	idle := []Depth{
		{Queue: "high", Pending: 0, Reserved: 0, Delayed: 0, NextDue: time.Time{}},
		{Queue: "default", Pending: 0, Reserved: 0, Delayed: 0, NextDue: time.Time{}},
		{Queue: "low", Pending: 0, Reserved: 0, Delayed: 9, NextDue: time.Time{}},
	}

	cases := []struct {
		name    string
		driver  Driver
		envName string
		depths  []Depth
		want    []string
	}{
		{
			name:   "redis workers get every queue and no --max-time",
			driver: DriverRedis,
			depths: depths,
			want: []string{
				"php", "artisan", "queue:work", "conn",
				"--queue=high,default,low", "--sleep=1", "--tries=1", "--timeout=60", "--memory=256",
			},
		},
		{
			name:    "database workers get the queues with pending jobs and --max-time",
			driver:  DriverDatabase,
			envName: "staging",
			depths:  depths,
			want: []string{
				"php", "artisan", "queue:work", "conn",
				"--queue=default,low", "--sleep=1", "--tries=1", "--timeout=60", "--memory=256",
				"--max-time=60", "--env=staging",
			},
		},
		{
			name:   "a database worker started while idle gets every queue",
			driver: DriverDatabase,
			depths: idle,
			want: []string{
				"php", "artisan", "queue:work", "conn",
				"--queue=high,default,low", "--sleep=1", "--tries=1", "--timeout=60", "--memory=256",
				"--max-time=60",
			},
		},
	}

	for _, tc := range cases {
		conn := testConnection(tc.driver)
		group := newTestGroup(t, conn, func(g *devconfig.Group) { g.Queues = []string{"high", "default", "low"} })
		workers := Workers{Command: []string{"php", "artisan"}, Connection: conn, EnvName: tc.envName}

		if got := workers.argv(group, tc.depths); !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}
