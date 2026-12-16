// Package laravel models a local Laravel application: its environment files,
// config, composer.lock and artisan, read without booting PHP where possible.
package laravel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultPHPBin is the php executable used when Options.PHPBin is empty.
const DefaultPHPBin = "php"

// DotEnv is the app's own environment file.
const DotEnv = ".env"

// EnvOverlay is the file that overlays DotEnv for the environment envName.
func EnvOverlay(envName string) string { return DotEnv + "." + envName }

// artisanFile is the entrypoint whose presence marks a Laravel app root.
const artisanFile = "artisan"

// ArtisanCommand is the argv that runs artisan with args under php, relative
// to the app root.
func ArtisanCommand(php []string, args ...string) []string {
	return slices.Concat(php, []string{artisanFile}, args)
}

// Options configures a Project.
type Options struct {
	// EnvName selects the environment that resolves env and config: empty is
	// the live app (.env); a name overlays .env.<name> and, for "testing",
	// phpunit.xml's <env> entries.
	EnvName string
	// PHPBin is the php executable artisan runs under; empty means
	// DefaultPHPBin.
	PHPBin string
	// Cache holds parsed project files across Projects; nil gives the
	// Project a cache of its own.
	Cache *Cache
}

// Project is a Laravel application root. It holds no parsed state itself:
// .env, composer.lock and config/*.php are read through its Cache, keyed by
// absolute path, so Projects on different roots never share data and an
// edited file is always re-read. A Project is immutable and safe for
// concurrent use.
type Project struct {
	root    string
	envName string
	phpBin  string
	cache   *Cache
}

// New returns the Project for the app rooted at root.
func New(root string, opts Options) *Project {
	phpBin := opts.PHPBin
	if phpBin == "" {
		phpBin = DefaultPHPBin
	}

	cache := opts.Cache
	if cache == nil {
		cache = NewCache()
	}

	return &Project{root: root, envName: opts.EnvName, phpBin: phpBin, cache: cache}
}

// ErrNoRoot reports that no directory up to the filesystem root holds an
// artisan file.
var ErrNoRoot = errors.New("no Laravel app (artisan file) found")

// FindRoot returns the nearest directory at or above dir that is a Laravel app
// root, as an absolute path.
func FindRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("find Laravel root from %s: %w", dir, err)
	}

	for cur := abs; ; {
		if IsRoot(cur) {
			return cur, nil
		}

		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("%w in %s or any parent", ErrNoRoot, abs)
		}

		cur = parent
	}
}

// IsRoot reports whether dir contains the artisan entrypoint.
func IsRoot(dir string) bool {
	if dir == "" {
		return false
	}

	info, err := os.Stat(filepath.Join(dir, artisanFile))

	return err == nil && !info.IsDir()
}

// Root is the absolute filesystem path of the app.
func (p *Project) Root() string { return p.root }

// Path joins rel onto the app root.
func (p *Project) Path(rel ...string) string {
	return filepath.Join(slices.Concat([]string{p.root}, rel)...)
}

// Env returns an environment value, falling back to def when missing or empty.
func (p *Project) Env(key, def string) string {
	if val, ok := p.EnvMap()[key]; ok && val != "" {
		return val
	}

	return def
}

// ── .env ─────────────────────────────────────────────────────────────────────

// EnvFile parses one dotenv file of the app (cached, read-only). A missing
// file is an empty map.
func (p *Project) EnvFile(name string) map[string]string {
	env, err := loadCached(p.cache, p.Path(name), func(raw []byte) (map[string]string, error) {
		return parseDotEnv(raw), nil
	})
	if err != nil {
		return map[string]string{}
	}

	return env
}

// EnvMap returns the project's effective environment (cached, read-only). For
// the live environment that is just .env. With an EnvName, .env.<name>
// overlays .env and, for "testing", phpunit.xml's <env> entries overlay both,
// mirroring how Laravel resolves config under tests. Only the project's own
// files are consulted, never the process environment, so resolution stays
// isolated per root.
func (p *Project) EnvMap() map[string]string {
	base := p.EnvFile(DotEnv)
	if p.envName == "" {
		return base
	}

	merged := maps.Clone(base)
	maps.Copy(merged, p.EnvFile(EnvOverlay(p.envName)))

	if p.envName == "testing" {
		maps.Copy(merged, p.phpunitEnv())
	}

	return merged
}

// phpunitEnv reads the <php><env name=… value=…> overrides from phpunit.xml (or
// phpunit.xml.dist), the values Laravel applies when running the test suite.
func (p *Project) phpunitEnv() map[string]string {
	for _, name := range []string{"phpunit.xml", "phpunit.xml.dist"} {
		env, err := loadCached(p.cache, p.Path(name), parsePhpunitEnv)
		if err == nil && len(env) > 0 {
			return env
		}
	}

	return map[string]string{}
}

// phpunitDoc is the slice of phpunit.xml that carries env overrides.
type phpunitDoc struct {
	Php phpunitPHP `xml:"php"`
}

type phpunitPHP struct {
	Env []phpunitEnvVar `xml:"env"`
}

type phpunitEnvVar struct {
	Name  string `xml:"name,attr"`
	Value string `xml:"value,attr"`
}

func parsePhpunitEnv(raw []byte) (map[string]string, error) {
	var doc phpunitDoc

	err := xml.Unmarshal(raw, &doc)
	if err != nil {
		return nil, fmt.Errorf("parse phpunit env: %w", err)
	}

	out := make(map[string]string, len(doc.Php.Env))
	for _, e := range doc.Php.Env {
		out[e.Name] = e.Value
	}

	return out, nil
}

// dotenv scanner buffer: start small, but allow long values (inline certs,
// JSON blobs) up to a sane cap.
const (
	dotenvBufInit = 64 * 1024
	dotenvBufMax  = 1024 * 1024
)

func parseDotEnv(raw []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, dotenvBufInit), dotenvBufMax)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		rawKey, rawVal, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}

		key := strings.TrimSpace(rawKey)
		val := strings.TrimSpace(rawVal)
		// Strip surrounding quotes (Laravel supports "..." and '...').
		if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') && val[len(val)-1] == val[0] {
			val = val[1 : len(val)-1]
		}

		out[key] = val
	}

	return out
}

// ── composer ─────────────────────────────────────────────────────────────────

// ComposerPackage is one installed package as composer.lock records it.
type ComposerPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ComposerLock is the slice of composer.lock this package reads.
type ComposerLock struct {
	Packages    []ComposerPackage `json:"packages"`
	PackagesDev []ComposerPackage `json:"packages-dev"` //nolint:tagliatelle // composer.lock's own key
}

// All returns the runtime and dev packages as one fresh slice. The lock is
// shared through the file cache, so this never appends into its slices.
func (lock *ComposerLock) All() []ComposerPackage {
	return slices.Concat(lock.Packages, lock.PackagesDev)
}

// ComposerLock returns the parsed composer.lock (cached, read-only).
func (p *Project) ComposerLock() (*ComposerLock, error) {
	return loadCached(p.cache, p.Path("composer.lock"), func(raw []byte) (*ComposerLock, error) {
		var lock ComposerLock

		err := json.Unmarshal(raw, &lock)
		if err != nil {
			return nil, fmt.Errorf("parse composer.lock: %w", err)
		}

		return &lock, nil
	})
}

// HasPackage reports whether the named composer package is installed.
func (p *Project) HasPackage(name string) bool {
	lock, err := p.ComposerLock()
	if err != nil {
		return false
	}

	isName := func(pkg ComposerPackage) bool { return pkg.Name == name }

	return slices.ContainsFunc(lock.Packages, isName) || slices.ContainsFunc(lock.PackagesDev, isName)
}

// ── php exec ─────────────────────────────────────────────────────────────────

// errArtisanFailed reads as "php artisan <args> failed: <stderr>".
var errArtisanFailed = errors.New("failed")

// Artisan runs `php artisan <args...>` in the project root and returns trimmed
// stdout. On failure the error includes stderr.
func (p *Project) Artisan(ctx context.Context, args ...string) (string, error) {
	//nolint:gosec // G204: running the user's configured php on their own artisan is the point
	cmd := exec.CommandContext(ctx, p.phpBin, slices.Concat([]string{p.Path(artisanFile)}, args)...)
	cmd.Dir = p.root

	var out, errb strings.Builder

	cmd.Stdout = &out
	cmd.Stderr = &errb

	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}

		return "", fmt.Errorf("php artisan %s %w: %s", strings.Join(args, " "), errArtisanFailed, msg)
	}

	return strings.TrimSpace(out.String()), nil
}

// PHPVersion returns the runtime PHP version (e.g. "8.3.10"), or "" when php
// is unavailable.
func (p *Project) PHPVersion(ctx context.Context) string {
	//nolint:gosec // G204: the php binary is the caller's own setting; the script is a constant
	cmd := exec.CommandContext(ctx, p.phpBin, "-r", "echo PHP_VERSION;")
	cmd.Dir = p.root

	out, err := cmd.Output()
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(out))
}

// ScalarString renders a config or JSON scalar as a string: strings as they
// are, numbers and booleans formatted, nil as "".
func ScalarString(value any) string {
	if value == nil {
		return ""
	}

	if s, ok := value.(string); ok {
		return s
	}

	return fmt.Sprint(value)
}
