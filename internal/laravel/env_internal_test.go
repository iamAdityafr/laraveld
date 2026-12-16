package laravel

import (
	"os"
	"path/filepath"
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

	// Default environment: just .env.
	live := New(dir, Options{EnvName: "", PHPBin: "", Cache: cache})
	if got := live.EnvMap()["DB_DATABASE"]; got != "app" {
		t.Fatalf("default DB_DATABASE = %q, want app", got)
	}

	// testing: .env.testing overlays .env, phpunit.xml overlays both, base keys survive.
	env := New(dir, Options{EnvName: "testing", PHPBin: "", Cache: cache}).EnvMap()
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
