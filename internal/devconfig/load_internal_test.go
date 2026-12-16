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

const mediaGroup = "media"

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
	defaultGroup.Queues = []string{DefaultGroupName, "mail"}
	defaultGroup.Max = 2

	media := DefaultGroup()
	media.Queues = []string{"transcode"}
	media.Max = 4
	media.JobsPerWorker = 1
	media.Memory = 512
	media.Timeout = Duration(time.Hour)

	want.Queue.Groups = map[string]Group{DefaultGroupName: defaultGroup, mediaGroup: media}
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

	want := map[string]Group{DefaultGroupName: wantDefault, mediaGroup: wantMedia}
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

type invalidFile struct {
	name    string
	content string
	pointer string
	message []string
}

func invalid(name, content, pointer string, message ...string) invalidFile {
	return invalidFile{name: name, content: content, pointer: pointer, message: message}
}

func invalidGroup(name, group, key string, message ...string) invalidFile {
	content := `{"queue": {"groups": {"` + DefaultGroupName + `": ` + group + `}}}`

	return invalid(name, content, groupsPointer+"/"+DefaultGroupName+"/"+key, message...)
}

func invalidKeys() []invalidFile {
	return []invalidFile{
		invalid("unknown top-level key", `{"serv": {}}`, "/serv",
			`unknown key "serv"`, "valid keys: $schema, php, processes, queue, serve, watch, ws"),
		invalid("unknown nested key", `{"serve": {"workers": 2, "servr": "octane"}}`, "/serve/servr",
			`unknown key "servr"`, "valid keys: on_change, reload, run, server, workers"),
		invalid("unknown key in a queue group", `{"queue": {"groups": {"media": {"maxx": 1}}}}`,
			"/queue/groups/media/maxx", `unknown key "maxx"`, "jobs_per_worker"),
		invalid("unknown key in a process", `{"processes": {"a/b": {"run": "x", "restart": true}}}`,
			"/processes/a~1b/restart", `unknown key "restart"`, "valid keys: cwd, env, run, watch"),
		invalid("missing required key", `{"processes": {"vite": {"watch": true}}}`, "/processes/vite", "run"),
		invalid("not an object", `[]`, "", `want "object"`),
		invalid("syntax error", "{\n  \"serve\": {,}\n}", "", "line 2, column 13"),
	}
}

func invalidValues() []invalidFile {
	return []invalidFile{
		invalid("wrong type", `{"serve": {"workers": "two"}}`, "/serve/workers", `want "integer"`),
		invalid("wrong type of an object", `{"queue": {"groups": {"default": []}}}`, "/queue/groups/default",
			`want "object"`),
		invalid("wrong type in an array", `{"watch": {"include": ["app", 3]}}`, "/watch/include/1", `want "string"`),
		invalid("enum", `{"serve": {"server": "octan"}}`, "/serve/server", "octan", "frankenphp"),
		invalid("unterminated quote in a command", `{"processes": {"vite": {"run": "npm run 'dev"}}}`,
			"/processes/vite/run", errUnterminatedQuote.Error()),
		invalid("empty command array", `{"ws": {"run": []}}`, "/ws/run", "minItems"),
		invalid("null list", `{"watch": {"include": null}}`, "/watch/include", `want "array"`),
		invalid("serve workers below 1", `{"serve": {"workers": 0}}`, "/serve/workers", minimumTag),
	}
}

func invalidGroups() []invalidFile {
	return []invalidFile{
		invalidGroup("bad duration", `{"poll": "5 seconds"}`, "poll", "duration"),
		invalidGroup("negative duration", `{"sleep": "-1s"}`, "sleep", errNegativeDuration.Error()),
		invalidGroup("null queue list", `{"queues": null}`, "queues", `want "array"`),
		invalidGroup("null max_time", `{"max_time": null}`, "max_time", `want "string"`),
		invalidGroup("group max below 1", `{"max": 0}`, "max", minimumTag),
		invalidGroup("negative tries", `{"tries": -1}`, "tries", minimumTag),
		invalidGroup("min above the default max", `{"min": 2}`, "min", errMinAboveMax.Error()),
		invalidGroup("zero poll", `{"poll": "0s"}`, "poll", errNotPositive.Error()),
		invalid("min above max", `{"queue": {"groups": {"a~b": {"min": 3, "max": 2}}}}`, "/queue/groups/a~0b/min",
			"3: "+errMinAboveMax.Error()+" 2"),
	}
}

func TestLoadInvalidFileNamesFileAndPointer(t *testing.T) {
	t.Parallel()

	for _, test := range slices.Concat(invalidKeys(), invalidValues(), invalidGroups()) {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			path := writeConfig(t, root, FileName, test.content)

			_, _, err := Load(root, "")

			cfgErr, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("got %v, want a *Error", err)
			}

			if cfgErr.File != path || cfgErr.Pointer != test.pointer {
				t.Errorf("at %s %q, want %s %q", cfgErr.File, cfgErr.Pointer, path, test.pointer)
			}

			text := err.Error()
			for _, want := range append([]string{path + ": " + test.pointer}, test.message...) {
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

	cfgErr, ok := errors.AsType[*Error](err)
	if !ok || cfgErr.File != local || cfgErr.Pointer != "/serve/wrokers" {
		t.Errorf("got %v, want an error at %s /serve/wrokers", err, local)
	}
}

func TestLoadNamesTheOverlayThatPutsMinAboveMax(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeConfig(t, root, FileName, `{"queue": {"groups": {"default": {"min": 2, "max": 3}}}}`)
	env := writeConfig(t, root, envFileName("staging"), `{"queue": {"groups": {"default": {"max": 1}}}}`)

	_, _, err := Load(root, "staging")

	cfgErr, ok := errors.AsType[*Error](err)
	if !ok || cfgErr.File != env || cfgErr.Pointer != "/queue/groups/default/min" {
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
		DefaultGroupName:       {group: DefaultGroup(), pointer: ""},
		"jobs_per_worker of 0": {group: jobs, pointer: "/jobs_per_worker"},
		"min above max":        {group: minAboveMax, pointer: PointerMin},
	}

	for name, test := range cases {
		err := test.group.Validate()
		if test.pointer == "" {
			if err != nil {
				t.Errorf("%s: Validate = %v, want nil", name, err)
			}

			continue
		}

		cfgErr, ok := errors.AsType[*Error](err)
		if !ok || cfgErr.Pointer != test.pointer || cfgErr.File != "" {
			t.Errorf("%s: Validate = %v, want an error at %s", name, err, test.pointer)
		}

		if !strings.HasPrefix(err.Error(), test.pointer+": ") {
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

	for duration, want := range cases {
		got := Duration(duration).String()
		if got != want {
			t.Errorf("Duration(%v).String() = %q, want %q", duration, got, want)
		}

		parsed, err := time.ParseDuration(got)
		if err != nil || parsed != duration {
			t.Errorf("%q parses to %v, %v; want %v", got, parsed, err, duration)
		}
	}
}

func TestQueueGroupUnknownReference(t *testing.T) {
	t.Parallel()

	queue := Queue{
		Connection: "",
		Worker:     nil,
		Wake:       true,
		Groups:     map[string]Group{mediaGroup: DefaultGroup(), DefaultGroupName: DefaultGroup()},
	}

	_, err := queue.Group("mail")
	if !errors.Is(err, ErrUnknownGroup) {
		t.Fatalf("got %v, want %v", err, ErrUnknownGroup)
	}

	for _, want := range []string{groupsPointer, `"mail"`, "configured: default, media"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}

	got, err := queue.Group(mediaGroup)
	if err != nil || !reflect.DeepEqual(got, DefaultGroup()) {
		t.Errorf("Group(media) = %+v, %v", got, err)
	}
}

func TestServeValidateNamesTheSetting(t *testing.T) {
	t.Parallel()

	serve := Defaults().Serve

	err := serve.Validate()
	if err != nil {
		t.Fatalf("defaults: %v", err)
	}

	serve.Workers = 0

	err = serve.Validate()

	cfgErr, ok := errors.AsType[*Error](err)
	if !ok || cfgErr.Pointer != PointerWorkers || cfgErr.File != "" {
		t.Fatalf("workers 0: %v, want an Error at %s", err, PointerWorkers)
	}
}

func TestCheckEnvName(t *testing.T) {
	t.Parallel()

	for name, valid := range map[string]bool{"": true, "testing": true, "../x": false, "a/b": false} {
		err := CheckEnvName(name)
		if (err == nil) != valid || (err != nil && !errors.Is(err, ErrInvalidEnv)) {
			t.Errorf("%q: %v, want valid=%v", name, err, valid)
		}
	}
}
