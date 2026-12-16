package laravel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvMapOverlay(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, body string) {
		err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "DB_DATABASE=app\nDB_USERNAME=root\n")
	write(".env.testing", "DB_DATABASE=app_testing\n")
	write("phpunit.xml", `<phpunit><php><env name="DB_HOST" value="127.0.0.1"/></php></phpunit>`)

	cache := NewCache()

	live := New(dir, Options{EnvName: "", PHP: nil, Cache: cache})
	if got := live.EnvMap()["DB_DATABASE"]; got != "app" {
		t.Fatalf("default DB_DATABASE = %q, want app", got)
	}

	env := New(dir, Options{EnvName: "testing", PHP: nil, Cache: cache}).EnvMap()
	if env["DB_DATABASE"] != "app_testing" {
		t.Fatalf(".env.testing overlay: DB_DATABASE = %q", env["DB_DATABASE"])
	}

	if env["DB_HOST"] != "127.0.0.1" {
		t.Fatalf("phpunit overlay: DB_HOST = %q", env["DB_HOST"])
	}

	if env["DB_USERNAME"] != "root" {
		t.Fatalf("base key lost: DB_USERNAME = %q", env["DB_USERNAME"])
	}
}

func TestParseDotEnv(t *testing.T) {
	t.Parallel()

	content := "APP_NAME=Laravel\n" +
		"# comment\n" +
		"DB_PASSWORD=\"se cret\"\n" +
		"DB_DATABASE='mydb'\n" +
		"EMPTY=\n" +
		"NOEQ\n"
	env := parseDotEnv([]byte(content))

	checks := map[string]string{
		"APP_NAME":    "Laravel",
		"DB_PASSWORD": "se cret",
		"DB_DATABASE": "mydb",
		"EMPTY":       "",
	}
	for k, want := range checks {
		if env[k] != want {
			t.Errorf("env[%q] = %q, want %q", k, env[k], want)
		}
	}

	if _, ok := env["NOEQ"]; ok {
		t.Error("NOEQ should be skipped")
	}
}

func TestParseDotEnvReadsPastALineOverOneMebibyte(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("x", 2<<20)

	env := parseDotEnv([]byte("FIRST=1\nCERT=\"" + long + "\"\nLAST='after'\n"))
	if env["FIRST"] != "1" || env["CERT"] != long || env["LAST"] != "after" {
		t.Fatalf(
			"parsed FIRST=%q, CERT of %d bytes, LAST=%q; want every key",
			env["FIRST"],
			len(env["CERT"]),
			env["LAST"],
		)
	}
}
