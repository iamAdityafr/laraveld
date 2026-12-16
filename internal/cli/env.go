package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/laravel"
)

const (
	noColorEnv = "NO_COLOR"
	envFlag    = "env"
)

var (
	errJSONAndPlain = errors.New("--json and --plain cannot be combined")
	errNotDirectory = errors.New("not a directory")
)

// Env is what every command runs with: the process it runs in and the global
// flags. Commands hold it from construction and read it once their flags are
// parsed.
type Env struct {
	process host
	dir     string
	envName string
	json    bool
	plain   bool
	quiet   bool
}

func newEnv(process host) *Env {
	return &Env{process: process, dir: "", envName: "", json: false, plain: false, quiet: false}
}

func (e *Env) registerFlags(flags *pflag.FlagSet) {
	flags.StringVarP(&e.dir, "dir", "C", e.dir,
		"the Laravel app to act on; default: the nearest ancestor with an artisan file")
	flags.StringVar(&e.envName, envFlag, e.envName,
		"overlay .env.<name> (and phpunit.xml for testing) on the app's .env")
	flags.BoolVar(&e.json, "json", e.json, "machine-readable JSON output")
	flags.BoolVar(&e.plain, "plain", e.plain, "plain text without colour; the default when stdout is not a terminal")
	flags.BoolVarP(&e.quiet, "quiet", "q", e.quiet, "no status lines on stderr")
}

func (e *Env) validate() error {
	if e.json && e.plain {
		return &UsageError{Advice: Advice{}, Err: errJSONAndPlain}
	}

	err := devconfig.CheckEnvName(e.envName)
	if err != nil {
		return &UsageError{Advice: Advice{}, Err: fmt.Errorf("--%s: %w", envFlag, err)}
	}

	return nil
}

// EnvName is the environment --env selects; empty is the app's own .env.
func (e *Env) EnvName() string { return e.envName }

// Root is the Laravel app the command acts on: the nearest directory at or
// above -C (default: the working directory) that has an artisan file.
func (e *Env) Root() (string, error) {
	dir := cmp.Or(e.dir, ".")

	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", &NotFoundError{Advice: Advice{}, Err: fmt.Errorf("-C: %w", err)}
	}

	if err != nil {
		return "", fmt.Errorf("-C: %w", err)
	}

	if !info.IsDir() {
		return "", &UsageError{Advice: Advice{}, Err: fmt.Errorf("-C %s: %w", dir, errNotDirectory)}
	}

	root, err := laravel.FindRoot(dir)
	if errors.Is(err, laravel.ErrNoRoot) {
		return "", &NotFoundError{
			Advice: Advice{
				Alternatives: nil,
				Hints:        []string{"run " + programName + " inside a Laravel app, or name one with -C <dir>"},
			},
			Err: err,
		}
	}

	if err != nil {
		return "", fmt.Errorf("find the Laravel app: %w", err)
	}

	return root, nil
}

type loadedApp struct {
	root    string
	cfg     devconfig.Config
	files   []string
	php     devconfig.Command
	project *laravel.Project
	include []string
	env     func(string) string
}

func (e *Env) loadApp() (loadedApp, error) {
	root, err := e.Root()
	if err != nil {
		return loadedApp{}, err
	}

	cfg, files, err := devconfig.Load(root, e.envName)
	if err != nil {
		return loadedApp{}, fmt.Errorf("load %s: %w", devconfig.FileName, err)
	}

	php, err := phpCommand(e.process.getenv, cfg.PHP)
	if err != nil {
		return loadedApp{}, err
	}

	project := laravel.New(root, laravel.Options{EnvName: e.envName, PHPBin: "", Cache: nil})

	return loadedApp{
		root:    root,
		cfg:     cfg,
		files:   files,
		php:     php,
		project: project,
		include: withEnvOverlay(cfg.Watch.Include, e.envName),
		env:     appEnv(e.process.getenv, project),
	}, nil
}

// Output is where the command writes, as the global flags and the process's
// terminals ask.
func (e *Env) Output() Output {
	mode := modePlain

	switch {
	case e.json:
		mode = modeJSON
	case !e.plain && e.process.stdoutTerminal:
		mode = modeStyled
	}

	paint := uncolored
	if mode == modeStyled && e.process.stderrTerminal && e.process.getenv(noColorEnv) == "" {
		paint = colored
	}

	childStdout := e.process.stdout
	if mode == modeJSON {
		childStdout = e.process.stderr
	}

	return Output{
		stdout:      e.process.stdout,
		stderr:      e.process.stderr,
		status:      e.process.stderr,
		prefix:      statusPrefix,
		childStdout: childStdout,
		childStderr: e.process.stderr,
		mode:        mode,
		quiet:       e.quiet,
		paint:       paint,
		observe:     unobserved,
	}
}

func (a loadedApp) watching() watchSet {
	return watchSet{include: a.include, exclude: a.cfg.Watch.Exclude}
}
