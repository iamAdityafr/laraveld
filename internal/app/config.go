package app

import (
	"os"

	"github.com/stubbedev/laraveld/internal/laravel"
	"github.com/stubbedev/laraveld/internal/runtime"
)

// Config holds the resolved server-wide settings. Per-repo settings (DB creds,
// paths) are resolved per request from the Laravel project root, not here.
type Config struct {
	// PHPBin is the php executable used to shell out to artisan.
	PHPBin string
	// DocsURL is the base URL for the docs_search proxy.
	DocsURL string
	// AuthToken, when set, requires HTTP clients to present it as a bearer token
	// (Authorization: Bearer <token>) or X-Mcp-Token header. Ignored for stdio.
	AuthToken string
	// StateHome is the base of the runtime directories of the apps'
	// running laraveld commands.
	StateHome string
}

func loadConfig() (Config, error) {
	stateHome, err := runtime.StateHome(os.Getenv)
	if err != nil {
		return Config{}, err
	}

	return Config{
		PHPBin:    envOr("LARAVELD_PHP", laravel.DefaultPHPBin),
		DocsURL:   envOr("LARAVELD_DOCS_URL", "https://boost.laravel.com"),
		AuthToken: os.Getenv("LARAVELD_TOKEN"),
		StateHome: stateHome,
	}, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return def
}
