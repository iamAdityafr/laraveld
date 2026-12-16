package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/testfs"
	"github.com/stubbedev/laraveld/internal/ws"
)

const invalidConfig = `{"queue": {"groups": {"media": {"min": 3, "max": 2}}}}`

func appWithConfig(t *testing.T, content string) (root, path string) {
	t.Helper()

	root, _ = laravelApp(t)
	path = filepath.Join(root, devconfig.FileName)
	testfs.Write(t, path, content)

	return root, path
}

func TestConfigPrintsDetectionAndFilesRead(t *testing.T) {
	t.Parallel()

	root, path := appWithConfig(t, `{"serve": {"server": "artisan"}, "ws": {"run": "node ws.js --port {port}"}}`)

	got, _ := runFake(t, "-C", root, "--json", configName)
	if got.exit != exitOK {
		t.Fatalf("exit = %d, stderr = %s", got.exit, got.stderr)
	}

	var effective struct {
		Serve struct {
			Server       string `json:"server"`
			DetectedFrom string `json:"detected_from"`
			Workers      int    `json:"workers"`
			Port         int    `json:"port"`
		} `json:"serve"`
		WS struct {
			Server       string   `json:"server"`
			DetectedFrom string   `json:"detected_from"`
			Run          []string `json:"run"`
			Port         int      `json:"port"`
		} `json:"ws"`
		Files []string `json:"files"`
	}

	err := json.Unmarshal([]byte(got.stdout), &effective)
	if err != nil {
		t.Fatalf("decode %s: %v", got.stdout, err)
	}

	wantServePort, wantWSPort := serve.Artisan().DefaultPort, ws.DefaultPort

	detected := effective.Serve
	if detected.Server != string(devconfig.ServerArtisan) || !strings.Contains(detected.DetectedFrom, devconfig.FileName) ||
		detected.Workers != devconfig.Defaults().Serve.Workers || detected.Port != wantServePort {
		t.Errorf("serve = %+v, want artisan from %s with the default workers on %d", detected, devconfig.FileName,
			wantServePort)
	}

	websockets := effective.WS
	if websockets.Server != "node" || !strings.Contains(websockets.DetectedFrom, devconfig.FileName) ||
		len(websockets.Run) != 4 || websockets.Port != wantWSPort {
		t.Errorf("ws = %+v, want node from ws.run on %d", websockets, wantWSPort)
	}

	if !slices.Equal(effective.Files, []string{path}) {
		t.Errorf("files = %q, want %q", effective.Files, path)
	}
}

func TestConfigReportsDetectionErrors(t *testing.T) {
	t.Parallel()

	root, _ := laravelApp(t)

	got, _ := runFake(t, "-C", root, "--json", configName)
	if got.exit != exitOK {
		t.Fatalf("exit = %d, stderr = %s", got.exit, got.stderr)
	}

	var effective struct {
		WS struct {
			Error string `json:"error"`
		} `json:"ws"`
		Files []string `json:"files"`
	}

	err := json.Unmarshal([]byte(got.stdout), &effective)
	if err != nil {
		t.Fatalf("decode %s: %v", got.stdout, err)
	}

	if effective.WS.Error == "" || effective.Files == nil || len(effective.Files) != 0 {
		t.Errorf("ws error %q, files %q; want the missing websocket server and an empty list", effective.WS.Error,
			effective.Files)
	}
}

func TestConfigCheckExitCodes(t *testing.T) {
	t.Parallel()

	valid, _ := appWithConfig(t, `{"serve": {"workers": 3}}`)
	invalid, path := appWithConfig(t, invalidConfig)
	none, _ := laravelApp(t)

	for root, want := range map[string]int{valid: exitOK, none: exitOK, invalid: exitUsage} {
		got, _ := runFake(t, "-C", root, configName, "--"+checkFlag)
		if got.exit != want {
			t.Errorf("%s: exit = %d, want %d; stderr = %s", root, got.exit, want, got.stderr)
		}

		if got.stdout != "" {
			t.Errorf("%s: stdout = %q, want nothing", root, got.stdout)
		}
	}

	got, _ := runFake(t, "-C", invalid, "--json", configName, "--"+checkFlag)
	for _, want := range []string{`"code":"invalid_config"`, path, "/queue/groups/media/min"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr %q does not contain %q", got.stderr, want)
		}
	}
}

func TestConfigSchemaIsTheCheckedInFile(t *testing.T) {
	t.Parallel()

	got, _ := runFake(t, configName, "--"+schemaFlag)
	if got.exit != exitOK {
		t.Fatalf("exit = %d, stderr = %s", got.exit, got.stderr)
	}

	checkedIn, err := os.ReadFile(filepath.Join("..", "..", devconfig.SchemaFile))
	if err != nil {
		t.Fatal(err)
	}

	if got.stdout != string(checkedIn) {
		t.Errorf("--%s differs from %s", schemaFlag, devconfig.SchemaFile)
	}
}

func TestConfigCheckAndSchemaAreExclusive(t *testing.T) {
	t.Parallel()

	got, _ := runFake(t, configName, "--"+checkFlag, "--"+schemaFlag)
	if got.exit != exitUsage {
		t.Errorf("exit = %d, want %d", got.exit, exitUsage)
	}
}

func TestInvalidConfigExitsUsage(t *testing.T) {
	t.Parallel()

	root, path := appWithConfig(t, invalidConfig)

	for _, command := range [][]string{{serveName}, {wsName}, {queueName}, {configName}} {
		got, _ := runFake(t, append([]string{"-C", root}, command...)...)
		if got.exit != exitUsage || !strings.Contains(got.stderr, path) {
			t.Errorf("%v: exit = %d, stderr = %q; want %d naming %s", command, got.exit, got.stderr, exitUsage, path)
		}
	}
}
