# laraveld

A fast, low-footprint [MCP](https://modelcontextprotocol.io) server for local
Laravel development, written in Go. It consolidates and replaces
[laravel/boost](https://github.com/laravel/boost) and
[laravel-telescope-mcp](https://github.com/lucianotonet/laravel-telescope-mcp)
into one binary — no PHP package to install in your app.

- **stdio and HTTP** transports.
- **MCP roots** (incl. the `X-Mcp-Root` HTTP header) so a single instance can
  serve many repos/worktrees.
- **Go-native** where possible: reads `.env`, `composer.lock`, `config/*.php`
  (parsed via a PHP AST — no PHP execution), log files, and talks to the database
  directly (mysql / mariadb / pgsql / sqlite). Falls back to `php`/`php artisan`
  only where the live app is unavoidable: `routes`, `artisan`, `tinker`,
  named-route `absolute_url`, and `config`/`db_connections` when a config uses
  array spreads or other dynamic code. `php` must be on `PATH` (or set
  `LARAVELD_PHP`) for those. `doctor` additionally shells to `composer audit`
  when `composer` is present (skips cleanly otherwise). Everything else —
  including `telescope_prune` (a direct `DELETE`) — is pure Go.
- **Works without Telescope** — Telescope-backed tools degrade with a clear
  message; everything else keeps working.

## Install

npm (auto-updating — `@latest` always fetches the newest release binary):

```sh
npx -y @stubbedev/laraveld@latest
```

Or pin it in an MCP client config:

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "npx",
      "args": ["-y", "@stubbedev/laraveld@latest"]
    }
  }
}
```

The npm package is a thin launcher that downloads the prebuilt Go binary for
your platform (linux x64/arm64, macOS arm64) on install — or on first run if the
install-time download is skipped. Set `LARAVELD_SKIP_DOWNLOAD=1` to skip it.

Composer (no Node at runtime — handy when the host already has PHP):

```sh
composer require --dev stubbedev/laraveld
```

This package is a Composer plugin. On install/update it downloads the prebuilt
Go binary for your platform (linux x64/arm64, macOS arm64) and registers it in the
project's `.mcp.json`:

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "vendor/stubbedev/laraveld/bin/laraveld",
      "args": ["mcp"]
    }
  }
}
```

The MCP client then execs the native binary directly — PHP is only the
installer, never in the request path. Composer prompts once to trust the plugin
(or pre-approve it):

```sh
composer config allow-plugins.stubbedev/laraveld true
```

The download matches the installed version, so pinning a tag pins the binary;
the relative path keeps the committed `.mcp.json` working for every teammate who
runs `composer install`. Set `LARAVELD_SKIP_DOWNLOAD=1` to skip the fetch and
the `.mcp.json` write.

npm and Composer download each release's binary once per user, verify it against
the release's `checksums.txt`, and keep it in
`$XDG_CACHE_HOME/laraveld/<version>/` (by default `~/.cache` on Linux,
`~/Library/Caches` on macOS), and hardlink it into every install, or copy it
where the install is on another filesystem. Further projects and git worktrees
on the same version install without downloading anything. Delete old version
directories to reclaim their space; installs keep their own link.

Homebrew:

```sh
brew tap stubbedev/tap
brew install stubbedev/tap/laraveld
```

Nix (binary cache at `xilos.dev`):

```sh
nix run github:stubbedev/laraveld
```

Go:

```sh
go install github.com/stubbedev/laraveld@latest
```

## Usage

```
laraveld <command> [flags]
```

`laraveld --help` lists the commands; `laraveld <command> --help` describes one.

| Command | Does |
|---|---|
| `mcp` | Serve the MCP tools on stdio, or over HTTP with `--http`. |
| `status` | Show what runs for the app and in which state; `--wait` blocks until every part runs and accepts connections. |
| `logs` | Show the output of the app's running parts; `-f` follows it. |
| `restart` | Restart parts of the running stack and wait until they run again. |
| `stop` | Stop every command running parts of the app, as SIGTERM would. |
| `version` | Print the version (also `--version`). |

Global flags:

| Flag | Meaning |
|---|---|
| `-C`, `--dir <dir>` | The Laravel app to act on. Default: the nearest ancestor of the working directory with an `artisan` file. |
| `--env <name>` | Overlay `.env.<name>` (and `phpunit.xml` for `testing`) on the app's `.env`. |
| `--json` | Machine output: one JSON document per result, JSON Lines for events, `{"error": {"code": "...", "message": "..."}}` on stderr for errors. |
| `--plain` | Plain text without colour; the default when stdout is not a terminal. |
| `-q`, `--quiet` | No status lines on stderr. |

Results go to stdout; status lines and errors go to stderr, prefixed
`laraveld: `. Colour is used only on a terminal with `NO_COLOR` unset.

Exit codes:

| Code | Meaning |
|---|---|
| 0 | Done; for a server: stopped by SIGINT/SIGTERM after a clean shutdown. |
| 1 | The operation failed. |
| 2 | Usage error (unknown command or flag, missing command on a terminal). |
| 4 | Not found (no Laravel app, nothing running for `status`, `logs`, `restart` or `stop`, an unknown part). |
| 5 | Timed out. |
| 130 | Interrupted before a clean shutdown finished. |

### MCP server

stdio (run from the Laravel app directory, or let the client pass its
workspace root):

```sh
laraveld mcp
```

HTTP (multi-repo; pass the project per request via header):

```sh
laraveld mcp --http                     # 127.0.0.1:8765/mcp
laraveld mcp --http=0.0.0.0:9000 --http-path=/laravel
# then call the endpoint with header:  X-Mcp-Root: /path/to/laravel-app
```

Example MCP client config (stdio):

```json
{
  "mcpServers": {
    "laraveld": {
      "command": "laraveld",
      "args": ["mcp"]
    }
  }
}
```

Configurations that start `laraveld` without a command keep working: with
stdin not a terminal, as an MCP client starts it, `laraveld` serves MCP on
stdio, and a top-level `--http`/`--http-path` is a spelling of `mcp --http`. In
a terminal, `laraveld` without a command prints the help and exits 2.

## Configuration

| Env var | Default | Purpose |
|---|---|---|
| `LARAVELD_PHP` | `php` | PHP binary used for artisan shell-outs. |
| `LARAVELD_HTTP_ADDR` | — | Enable HTTP on this address (or use `--http`). |
| `LARAVELD_HTTP` | — | Truthy (`1`/`true`) enables HTTP on the default `127.0.0.1:8765`. |
| `LARAVELD_HTTP_PATH` | `/mcp` | HTTP endpoint path (`--http-path`). |
| `LARAVELD_TOKEN` | — | If set, HTTP clients must send it as `Authorization: Bearer <token>` (or `X-Mcp-Token`). Ignored for stdio. |
| `LARAVELD_DOCS_URL` | `https://boost.laravel.com` | Docs search backend. |

## Tools

All tools are exposed up front. Works on any Laravel app:

- `app_info` — PHP/Laravel versions, env, installed composer packages.
- `doctor` — health check: missing `.env`/`APP_KEY`, stale config/route/event caches (which silently ignore source & `.env` edits), DB connectivity, vulnerable composer packages (`composer audit`), jobs pending while no `laraveld` worker group runs. Set `audit=false` to skip the network call.
- `profile` — per-request profiling: total time, query breakdown, slowest queries, and **N+1 detection** (statements that ran 2+ times after normalizing bound values). Reads from **Telescope** (`telescope_entries`, grouped by request — no extra package needed), or the **Clockwork** (`storage/clockwork`) / **Debugbar** (`storage/debugbar`) storage files when present. Auto-detects the source; no app boot.
- `state` — live backend state. `kind=cache` reads a cache entry (value + TTL) or, without a `key`, store stats/sample keys; `kind=queue` reports pending + recent failed jobs with decoded payloads. Backends: database, **redis** (built-in client — no dependency), file. Honors `env=testing`.
- `db_connections` — every configured connection (from `config/database.php`, passwords masked).
- `db_schema` — list tables, or describe one table's columns/indexes/FKs (honors table prefix).
- `db_query` — **read-only** SQL (SELECT/SHOW/EXPLAIN/DESCRIBE/WITH/PRAGMA only).
  - The three `db_*` tools accept `env=testing` (or any env name) to target the **test database**: it overlays `.env.testing` and, for `testing`, `phpunit.xml` `<env>` entries over `.env` — matching how Laravel resolves config under tests.
- `models` — discover Eloquent models across `app/`, `app/Modules/`, `Modules/`, `src/` (AST parse, no PHP run): table, fillable, casts, relationships.
- `logs` — application + frontend logs. `source=app` (default) tails the newest `laravel*.log` (resolved via `config/logging.php`, honoring a custom `LOG_CHANNEL`/path and daily rotation), filterable by `level`; `source=error` returns the last error-level entry; `source=browser` tails `storage/logs/browser.log`; `source=dev` tails the output of the parts `laraveld` runs (every part, each line prefixed `name | `, or one with `name`).
- `dev_status` — what `laraveld up`, `serve`, `queue`, `ws` or `run` runs for the app: each part's state (`starting`, `running`, `backoff`, `gave_up`, `stopped`), pid, port and URL, restarts with the last reason, and for queue groups the workers and pending/reserved/delayed jobs. With nothing running: `{"running": false}` and the command that starts it.
- `dev_restart` — restart parts by name (every part without `names`) and wait until they run again: a process restarts, a queue group drains its workers, a server `serve` does not run itself is reloaded.
- `routes` — `php artisan route:list`, filterable.
- `config` — read any `config/*.php` value by dotted key (native AST parse, env-resolved, **secrets redacted**); falls back to PHP when a config uses array spreads / dynamic code so nothing is omitted; omit the key to list config files.
- `absolute_url` — build a URL from `APP_URL` (path or named route).
- `artisan` — run allowlisted **read-only** artisan commands (`about`, `db:show`, `migrate:status`, `queue:failed`, `schedule:list`, `event:list`, …).
- `docs_search` — search version-matched Laravel-ecosystem docs.
- `tinker` — execute arbitrary PHP in the app context (available when `laravel/tinker` is installed).

Requires Laravel Telescope (degrades gracefully when absent):

- `telescope` — query telemetry by type (`requests`, `queries`, `exceptions`,
  `jobs`, `mail`, `cache`, …), with filters `slow`, `since_hours`, `tag`,
  `request_id`, and `id` (single entry).
- `telescope_prune` — delete old Telescope entries (`hours`, default 24).

## Development

```sh
just check    # every gate in order: vet, lint, test, build, sync nix/package.nix vendorHash
just vet      # go vet ./...
just lint     # golangci-lint run (config in .golangci.yml)
just test     # go test ./...
just build    # compile-check every package
just fmt      # apply the gofumpt, gci and golines formatters
```

Linting runs every golangci-lint linter (`default: all`; only deprecated ones
are off, in favour of their replacements). An intentional exception is a
`//nolint:<linter> // <reason>` on the exact line, which `nolintlint` checks.

Every dev tool (Go pinned to the version go.mod declares, gopls,
golangci-lint, delve, just, git, gh) comes from the flake: `nix develop`, or
`direnv allow` (the tracked `.envrc` runs `use flake`). The shell sets `GOTOOLCHAIN=local`
and `CGO_ENABLED=0`. The package itself lives in `nix/package.nix`; after a
dependency change, `just sync-flake` refreshes its `vendorHash`.

CI runs build/test/lint and the nix check (`ci.yml`), plus CodeQL, Grype,
govulncheck and dependency review (`security.yml`). Dependabot keeps Go
modules and pinned actions current.

### PHP syntax support

`config/*.php` and model files are parsed with a PHP 8.1 grammar (the newest
[php-parser](https://github.com/VKCOM/php-parser) implements). Files using
later syntax, such as DNF types, typed class constants, property hooks,
asymmetric visibility or the 8.5 pipe operator, still work: a config that
can't be read statically is resolved through PHP instead, and an affected model
is listed with `partial: true`.

Releases are cut with `just release-patch|minor|major` (tags `vX.Y.Z`), which
trigger multi-arch binary builds, the nix cache push, the GitHub release, and
the Homebrew tap bump.

## License

MIT
