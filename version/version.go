// Package version identifies the build: the program's name and its version,
// the latter overridden via -ldflags at release time (see nix/package.nix and
// .github/workflows/release.yml).
package version

// Name is the program's name: its command, its MCP server name, and the stem
// of the files and directories it owns.
const Name = "laraveld"

// Version is the server version. Defaults to "dev"; release builds set it via
// -X github.com/stubbedev/laraveld/version.Version=<tag>.
var Version = "dev" //nolint:gochecknoglobals // -ldflags -X can only set a package-level string var
