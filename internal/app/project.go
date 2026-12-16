package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel"
)

// toolEnv is what tool calls share beyond their arguments: the server settings
// and the parsed-file cache, built once per process.
type toolEnv struct {
	cfg   Config
	cache *laravel.Cache
}

func newToolEnv(cfg Config) toolEnv {
	return toolEnv{cfg: cfg, cache: laravel.NewCache()}
}

type toolEnvKey struct{}

func ctxWithToolEnv(ctx context.Context, env toolEnv) context.Context {
	return context.WithValue(ctx, toolEnvKey{}, env)
}

var errNoToolEnv = errors.New("tool call context carries no tool environment")

func toolEnvFromCtx(ctx context.Context) (toolEnv, error) {
	env, ok := ctx.Value(toolEnvKey{}).(toolEnv)
	if !ok {
		return toolEnv{}, errNoToolEnv
	}

	return env, nil
}

// liveEnv selects the app's live environment (.env) in resolveProject.
const liveEnv = ""

// resolveProject picks the Laravel project for the in-flight call from the MCP
// roots (header-pinned or session), falling back to the process working
// directory. It prefers a root that actually looks like a Laravel app. envName
// selects the environment, as laravel.Options.EnvName does.
func resolveProject(ctx context.Context, req *mcp.CallToolRequest, envName string) (*laravel.Project, error) {
	env, err := toolEnvFromCtx(ctx)
	if err != nil {
		return nil, err
	}

	var candidates []string

	for _, r := range resolveRoots(ctx, req) {
		if p := r.path(); p != "" {
			candidates = append(candidates, p)
		}
	}

	cwd, err := os.Getwd()
	if err == nil {
		candidates = append(candidates, cwd)
	}

	// First, a candidate that is a Laravel app.
	for _, candidate := range candidates {
		if laravel.IsRoot(candidate) {
			abs, _ := filepath.Abs(candidate)

			return laravel.New(abs, laravel.Options{EnvName: envName, PHPBin: env.cfg.PHPBin, Cache: env.cache}), nil
		}
	}
	// Else the first existing directory (lets tools give a precise error).
	for _, candidate := range candidates {
		info, statErr := os.Stat(candidate)
		if statErr == nil && info.IsDir() {
			abs, _ := filepath.Abs(candidate)

			return nil, fmt.Errorf("%s %w", abs, errLaravelNotApp)
		}
	}

	return nil, errLaravelNoRoot
}

// Root resolution failures, worded as the fix the user should make.
var (
	errLaravelNotApp = errors.New(
		"does not look like a Laravel app (no artisan/composer.json); " +
			"set the MCP root or X-Mcp-Root header to the app directory",
	)
	errLaravelNoRoot = errors.New(
		"no Laravel project root found; run from the app directory, or set the MCP root / X-Mcp-Root header",
	)
)
