package devconfig

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/laraveld/internal/testfs"
)

func writeConfig(t *testing.T, root, name, content string) string {
	t.Helper()

	path := filepath.Join(root, name)
	testfs.Write(t, path, content)

	return path
}

func TestLoadWithoutFileReturnsDefaults(t *testing.T) {
	t.Parallel()

	cfg, files, err := Load(t.TempDir(), "production")
	if err != nil {
		t.Fatal(err)
	}

	if files != nil {
		t.Errorf("files = %q, want none", files)
	}

	if !reflect.DeepEqual(cfg, Defaults()) {
		t.Errorf("Load = %+v, want Defaults %+v", cfg, Defaults())
	}
}

func TestLoadIssueExample(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeConfig(t, root, FileName, `{
  "$schema": "`+SchemaURL+`",
  "php": "frankenphp php-cli",
  "serve": {"server": "octane", "workers": 4, "on_change": "reload"},
  "queue": {
    "connection": "redis",
    "groups": {
      "default": {"queues": ["default", "mail"], "max": 2},
      "media": {"queues": ["transcode"], "max": 4, "jobs_per_worker": 1, "memory": 512, "timeout": "1h"}
    }
  },
  "ws": {},
  "processes": {
    "vite": {"run": ["npm", "run", "dev"]},
    "scheduler": {"run": "php artisan schedule:work", "watch": true, "env": {"A": "b"}}
  }
}`)

	cfg, _, err := Load(root, "")
	if err != nil {
		t.Fatal(err)
	}

	want := Defaults()
	want.PHP = Command{"frankenphp", "php-cli"}
	want.Serve.Server = ServerOctane
	want.Serve.Workers = 4
	want.Serve.OnChange = OnChangeReload
	want.Queue.Connection = "redis"

	defaultGroup := DefaultGroup()
	defaultGroup.Queues = []string{"default", "mail"}
	defaultGroup.Max = 2

	media := DefaultGroup()
	media.Queues = []string{"transcode"}
	media.Max = 4
	media.JobsPerWorker = 1
	media.Memory = 512
	media.Timeout = Duration(time.Hour)

	want.Queue.Groups = map[string]Group{"default": defaultGroup, "media": media}
	want.Processes = map[string]Process{
		"vite": {Run: Command{"npm", "run", "dev"}, Watch: false, Cwd: "", Env: nil},
		"scheduler": {
			Run:   Command{"php", "artisan", "schedule:work"},
			Watch: true,
			Cwd:   "",
			Env:   map[string]string{"A": "b"},
		},
	}

	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("Load =\n%+v\nwant\n%+v", cfg, want)
	}
}

func TestLoadMergeOrder(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	base := writeConfig(t, root, FileName, `{
  "watch": {"include": ["app", "routes"]},
  "serve": {"workers": 3, "run": "base-server"},
  "queue": {"groups": {"default": {"queues": ["a", "b"], "max": 2, "poll": "2s"}}}
}`)
	env := writeConfig(t, root, envFileName("staging"), `{
  "watch": {"include": ["app"]},
  "serve": {"workers": 5},
  "queue": {"groups": {"default": {"max": 3}, "media": {"max": 4}}}
}`)
	local := writeConfig(t, root, envFileName(localEnv), `{
  "serve": {"run": ["local-server", "--port={port}"]},
  "queue": {"groups": {"default": {"queues": ["c"]}}}
}`)
	writeConfig(t, root, envFileName("production"), `{"serve": {"workers": 99}}`)

	cfg, files, err := Load(root, "staging")
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{base, env, local}; !slices.Equal(files, want) {
		t.Errorf("files = %q, want %q", files, want)
	}

	if want := []string{"app"}; !slices.Equal(cfg.Watch.Include, want) {
		t.Errorf("watch.include = %q, want %q: arrays replace", cfg.Watch.Include, want)
	}

	if !slices.Equal(cfg.Watch.Exclude, Defaults().Watch.Exclude) {
		t.Errorf("watch.exclude = %q, want the default", cfg.Watch.Exclude)
	}

	if cfg.Serve.Workers != 5 {
		t.Errorf("serve.workers = %d, want 5 from the env file", cfg.Serve.Workers)
	}

	if want := (Command{"local-server", "--port={port}"}); !slices.Equal(cfg.Serve.Run, want) {
		t.Errorf("serve.run = %q, want %q from the local file", cfg.Serve.Run, want)
	}

	wantDefault := DefaultGroup()
	wantDefault.Queues = []string{"c"}
	wantDefault.Max = 3
	wantDefault.Poll = Duration(2 * time.Second)

	wantMedia := DefaultGroup()
	wantMedia.Max = 4

	want := map[string]Group{"default": wantDefault, "media": wantMedia}
	if !reflect.DeepEqual(cfg.Queue.Groups, want) {
		t.Errorf("queue.groups = %+v, want %+v", cfg.Queue.Groups, want)
	}
}

func TestLoadLocalEnvReadsLocalFileOnce(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	local := writeConfig(t, root, envFileName(localEnv), `{"serve": {"workers": 7}}`)

	cfg, files, err := Load(root, localEnv)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(files, []string{local}) {
		t.Errorf("files = %q, want only %q", files, local)
	}

	if cfg.Serve.Workers != 7 {
		t.Errorf("serve.workers = %d, want 7", cfg.Serve.Workers)
	}
}

func TestLoadRejectsEnvWithPathSeparator(t *testing.T) {
	t.Parallel()

	_, _, err := Load(t.TempDir(), "../x")
	if !errors.Is(err, ErrInvalidEnv) {
		t.Errorf("got %v, want %v", err, ErrInvalidEnv)
	}
}

func TestLoadInvalidFileNamesFileAndPointer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
		pointer string
		message []string
	}{
		{
			name:    "unknown top-level key",
			content: `{"serv": {}}`,
			pointer: "/serv",
			message: []string{`unknown key "serv"`, "valid keys: $schema, php, processes, queue, serve, watch, ws"},
		},
		{
			name:    "unknown nested key",
			content: `{"serve": {"workers": 2, "servr": "octane"}}`,
			pointer: "/serve/servr",
			message: []string{`unknown key "servr"`, "valid keys: on_change, reload, run, server, workers"},
		},
		{
			name:    "unknown key in a queue group",
			content: `{"queue": {"groups": {"media": {"maxx": 1}}}}`,
			pointer: "/queue/groups/media/maxx",
			message: []string{`unknown key "maxx"`, "jobs_per_worker"},
		},
		{
			name:    "unknown key in a process",
			content: `{"processes": {"a/b": {"run": "x", "restart": true}}}`,
			pointer: "/processes/a~1b/restart",
			message: []string{`unknown key "restart"`, "valid keys: cwd, env, run, watch"},
		},
		{
			name:    "wrong type",
			content: `{"serve": {"workers": "two"}}`,
			pointer: "/serve/workers",
			message: []string{`want "integer"`},
		},
		{
			name:    "wrong type of an object",
			content: `{"queue": {"groups": {"default": []}}}`,
			pointer: "/queue/groups/default",
			message: []string{`want "object"`},
		},
		{
			name:    "wrong type in an array",
			content: `{"watch": {"include": ["app", 3]}}`,
			pointer: "/watch/include/1",
			message: []string{`want "string"`},
		},
		{
			name:    "enum",
			content: `{"serve": {"server": "octan"}}`,
			pointer: "/serve/server",
			message: []string{"octan", "frankenphp"},
		},
		{
			name:    "unterminated quote in a command",
			content: `{"processes": {"vite": {"run": "npm run 'dev"}}}`,
			pointer: "/processes/vite/run",
			message: []string{errUnterminatedQuote.Error()},
		},
		{
			name:    "empty command array",
			content: `{"ws": {"run": []}}`,
			pointer: "/ws/run",
			message: []string{"minItems"},
		},
		{
			name:    "bad duration",
			content: `{"queue": {"groups": {"default": {"poll": "5 seconds"}}}}`,
			pointer: "/queue/groups/default/poll",
			message: []string{"duration"},
		},
		{
			name:    "negative duration",
			content: `{"queue": {"groups": {"default": {"sleep": "-1s"}}}}`,
			pointer: "/queue/groups/default/sleep",
			message: []string{errNegativeDuration.Error()},
		},
		{
			name:    "missing required key",
			content: `{"processes": {"vite": {"watch": true}}}`,
			pointer: "/processes/vite",
			message: []string{"run"},
		},
		{
			name:    "null list",
			content: `{"watch": {"include": null}}`,
			pointer: "/watch/include",
			message: []string{`want "array"`},
		},
		{
			name:    "null queue list",
			content: `{"queue": {"groups": {"default": {"queues": null}}}}`,
			pointer: "/queue/groups/default/queues",
			message: []string{`want "array"`},
		},
		{
			name:    "null max_time",
			content: `{"queue": {"groups": {"default": {"max_time": null}}}}`,
			pointer: "/queue/groups/default/max_time",
			message: []string{`want "string"`},
		},
		{
			name:    "serve workers below 1",
			content: `{"serve": {"workers": 0}}`,
			pointer: "/serve/workers",
			message: []string{"minimum"},
		},
		{
			name:    "group max below 1",
			content: `{"queue": {"groups": {"default": {"max": 0}}}}`,
			pointer: "/queue/groups/default/max",
			message: []string{"minimum"},
		},
		{
			name:    "negative tries",
			content: `{"queue": {"groups": {"default": {"tries": -1}}}}`,
			pointer: "/queue/groups/default/tries",
			message: []string{"minimum"},
		},
		{
			name:    "min above max",
			content: `{"queue": {"groups": {"a~b": {"min": 3, "max": 2}}}}`,
			pointer: "/queue/groups/a~0b/min",
			message: []string{"3: " + errMinAboveMax.Error() + " 2"},
		},
		{
			name:    "min above the default max",
			content: `{"queue": {"groups": {"default": {"min": 2}}}}`,
			pointer: "/queue/groups/default/min",
			message: []string{errMinAboveMax.Error()},
		},
		{
			name:    "zero poll",
			content: `{"queue": {"groups": {"default": {"poll": "0s"}}}}`,
			pointer: "/queue/groups/default/poll",
			message: []string{errNotPositive.Error()},
		},
		{
			name:    "not an object",
			content: `[]`,
			pointer: "",
			message: []string{`want "object"`},
		},
		{
			name:    "syntax error",
			content: "{\n  \"serve\": {,}\n}",
			pointer: "",
			message: []string{"line 2, column 13"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			path := writeConfig(t, root, FileName, c.content)

			_, _, err := Load(root, "")

			var cfgErr *Error
			if !errors.As(err, &cfgErr) {
				t.Fatalf("got %v, want a *Error", err)
			}

			if cfgErr.File != path || cfgErr.Pointer != c.pointer {
				t.Errorf("at %s %q, want %s %q", cfgErr.File, cfgErr.Pointer, path, c.pointer)
			}

			text := err.Error()
			for _, want := range append([]string{path + ": " + c.pointer}, c.message...) {
				if !strings.Contains(text, want) {
					t.Errorf("error %q does not contain %q", text, want)
				}
			}
		})
	}
}

func TestLoadNamesTheOverlayThatIsInvalid(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeConfig(t, root, FileName, `{"serve": {"workers": 2}}`)
	local := writeConfig(t, root, envFileName(localEnv), `{"serve": {"wrokers": 2}}`)

	_, _, err := Load(root, "")

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || cfgErr.File != local || cfgErr.Pointer != "/serve/wrokers" {
		t.Errorf("got %v, want an error at %s /serve/wrokers", err, local)
	}
}

func TestLoadNamesTheOverlayThatPutsMinAboveMax(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeConfig(t, root, FileName, `{"queue": {"groups": {"default": {"min": 2, "max": 3}}}}`)
	env := writeConfig(t, root, envFileName("staging"), `{"queue": {"groups": {"default": {"max": 1}}}}`)

	_, _, err := Load(root, "staging")

	var cfgErr *Error
	if !errors.As(err, &cfgErr) || cfgErr.File != env || cfgErr.Pointer != "/queue/groups/default/min" {
		t.Errorf("got %v, want an error at %s /queue/groups/default/min", err, env)
	}
}

func TestGroupValidate(t *testing.T) {
	t.Parallel()

	jobs := DefaultGroup()
	jobs.JobsPerWorker = 0

	minAboveMax := DefaultGroup()
	minAboveMax.Min = 2

	cases := map[string]struct {
		group   Group
		pointer string
	}{
		"default":              {group: DefaultGroup(), pointer: ""},
		"jobs_per_worker of 0": {group: jobs, pointer: "/jobs_per_worker"},
		"min above max":        {group: minAboveMax, pointer: PointerMin},
	}

	for name, c := range cases {
		err := c.group.Validate()
		if c.pointer == "" {
			if err != nil {
				t.Errorf("%s: Validate = %v, want nil", name, err)
			}

			continue
		}

		var cfgErr *Error
		if !errors.As(err, &cfgErr) || cfgErr.Pointer != c.pointer || cfgErr.File != "" {
			t.Errorf("%s: Validate = %v, want an error at %s", name, err, c.pointer)
		}

		if !strings.HasPrefix(err.Error(), c.pointer+": ") {
			t.Errorf("%s: error %q does not start with its pointer", name, err)
		}
	}
}

func TestDurationShortestForm(t *testing.T) {
	t.Parallel()

	cases := map[time.Duration]string{
		0:                                   "0s",
		10 * time.Second:                    "10s",
		time.Minute:                         "1m",
		10 * time.Minute:                    "10m",
		time.Hour:                           "1h",
		time.Hour + 30*time.Minute:          "1h30m",
		time.Hour + 30*time.Second:          "1h0m30s",
		time.Minute + 1500*time.Millisecond: "1m1.5s",
	}

	for d, want := range cases {
		got := Duration(d).String()
		if got != want {
			t.Errorf("Duration(%v).String() = %q, want %q", d, got, want)
		}

		parsed, err := time.ParseDuration(got)
		if err != nil || parsed != d {
			t.Errorf("%q parses to %v, %v; want %v", got, parsed, err, d)
		}
	}
}

func TestQueueGroupUnknownReference(t *testing.T) {
	t.Parallel()

	q := Queue{
		Connection: "",
		Worker:     nil,
		Wake:       true,
		Groups:     map[string]Group{"media": DefaultGroup(), "default": DefaultGroup()},
	}

	_, err := q.Group("mail")
	if !errors.Is(err, ErrUnknownGroup) {
		t.Fatalf("got %v, want %v", err, ErrUnknownGroup)
	}

	for _, want := range []string{groupsPointer, `"mail"`, "configured: default, media"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}

	got, err := q.Group("media")
	if err != nil || !reflect.DeepEqual(got, DefaultGroup()) {
		t.Errorf("Group(media) = %+v, %v", got, err)
	}
}

func TestServeValidateNamesTheSetting(t *testing.T) {
	t.Parallel()

	serve := Defaults().Serve
	if err := serve.Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}

	serve.Workers = 0

	var invalid *Error
	if err := serve.Validate(); !errors.As(err, &invalid) || invalid.Pointer != PointerWorkers || invalid.File != "" {
		t.Fatalf("workers 0: %v, want an Error at %s", err, PointerWorkers)
	}
}

func TestCheckEnvName(t *testing.T) {
	t.Parallel()

	for name, valid := range map[string]bool{"": true, "testing": true, "../x": false, "a/b": false} {
		if err := CheckEnvName(name); (err == nil) != valid || (err != nil && !errors.Is(err, ErrInvalidEnv)) {
			t.Errorf("%q: %v, want valid=%v", name, err, valid)
		}
	}
}
