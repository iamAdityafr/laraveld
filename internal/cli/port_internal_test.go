package cli

import (
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/testfs"
)

const (
	octanePortKey = "OCTANE_PORT"
	procTCPHeader = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
)

func TestResolvePort(t *testing.T) {
	t.Parallel()

	keys := []string{serve.PortVar, octanePortKey}
	cases := []struct {
		name string
		flag int
		env  map[string]string
		want int
		err  error
	}{
		{"default", 0, map[string]string{}, 8000, nil},
		{"env key", 0, map[string]string{octanePortKey: "8100"}, 8100, nil},
		{"$PORT beats the env key", 0, map[string]string{serve.PortVar: "8200", octanePortKey: "8100"}, 8200, nil},
		{"--port beats $PORT", 8300, map[string]string{serve.PortVar: "8200", octanePortKey: "8100"}, 8300, nil},
		{"not a number", 0, map[string]string{serve.PortVar: "http"}, 0, errPortRange},
		{"out of range", 0, map[string]string{octanePortKey: "70000"}, 0, errPortRange},
		{"negative flag", -1, map[string]string{}, 0, errPortRange},
	}

	for _, tc := range cases {
		got, err := ResolvePort(tc.flag, func(key string) string { return tc.env[key] }, keys, 8000)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%s: ResolvePort = %d, %v; want %d, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
}

func TestAppEnvPrefersTheProcessEnvironment(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	testfs.Write(t, filepath.Join(root, laravel.DotEnv), "OCTANE_PORT=8100\nSERVER_PORT=8400\n")

	project := laravel.New(root, laravel.Options{EnvName: "", PHPBin: "", Cache: nil})
	lookup := appEnv(func(key string) string { return map[string]string{octanePortKey: "9000"}[key] }, project)

	if got := lookup(octanePortKey); got != "9000" {
		t.Errorf("%s = %q, want the process value", octanePortKey, got)
	}

	if got := lookup("SERVER_PORT"); got != "8400" {
		t.Errorf("SERVER_PORT = %q, want the .env value", got)
	}
}

func TestPortHolder(t *testing.T) {
	t.Parallel()

	proc := fstest.MapFS{
		"net/tcp": {Data: []byte(procTCPHeader +
			"   0: 0100007F:1F40 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 4242 1\n" +
			"   1: 0100007F:1F40 0100007F:9C40 01 00000000:00000000 00:00000000 00000000  1000        0 4343 1\n")},
		"net/tcp6":     {Data: []byte(procTCPHeader)},
		"self/fd/3":    {Data: []byte("socket:[4242]"), Mode: fs.ModeSymlink},
		"77/fd/0":      {Data: []byte("/dev/null"), Mode: fs.ModeSymlink},
		"77/fd/4":      {Data: []byte("socket:[4343]"), Mode: fs.ModeSymlink},
		"77/cmdline":   {Data: []byte("php\x00artisan\x00tinker\x00")},
		"4123/fd/9":    {Data: []byte("socket:[4242]"), Mode: fs.ModeSymlink},
		"4123/cmdline": {Data: []byte("php\x00artisan\x00serve\x00")},
	}

	holder, found := portHolder(proc, 8000)
	if !found || holder != "pid 4123 (php artisan serve)" {
		t.Fatalf("holder of 8000 = %q (found %v), want pid 4123 (php artisan serve)", holder, found)
	}

	if holder, found := portHolder(proc, 8001); found {
		t.Fatalf("holder of 8001 = %q, want none", holder)
	}
}

func TestCheckPortFreeNamesTheHolder(t *testing.T) {
	t.Parallel()

	listener, port := listen(t)

	err := checkPortFree(defaultHost, port)
	if !errors.Is(err, errPortInUse) {
		t.Fatalf("err = %v, want the port in use", err)
	}

	if runtime.GOOS == "linux" && !strings.Contains(err.Error(), "pid "+strconv.Itoa(os.Getpid())+" (") {
		t.Fatalf("err = %v, want it to name this process", err)
	}

	err = listener.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = checkPortFree(defaultHost, port)
	if err != nil {
		t.Fatalf("a released port: %v", err)
	}
}

func listen(t *testing.T) (net.Listener, int) {
	t.Helper()

	listener, err := net.Listen("tcp", net.JoinHostPort(defaultHost, "0"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = listener.Close() })

	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", listener.Addr())
	}

	return listener, addr.Port
}

func freePort(t *testing.T) int {
	t.Helper()

	listener, port := listen(t)

	err := listener.Close()
	if err != nil {
		t.Fatal(err)
	}

	return port
}
