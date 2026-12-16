package laravel

import (
	"os/exec"
	"strings"
	"testing"
)

// mcpModulePrefix is the import path prefix of the MCP SDK.
const mcpModulePrefix = "github.com/modelcontextprotocol/"

// goList runs `go list args...` in this package's directory and returns its
// output lines.
func goList(t *testing.T, args ...string) []string {
	t.Helper()

	//nolint:gosec // G204: args are this file's constants, run through the go tool under test
	out, err := exec.CommandContext(t.Context(), "go", append([]string{"list"}, args...)...).Output()
	if err != nil {
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}

	return strings.Fields(string(out))
}

// The project model and the Redis client are shared by every command, so they
// must not pull in the MCP server or its SDK.
func TestNoMCPDependencies(t *testing.T) {
	t.Parallel()

	module := goList(t, "-m", "-f", "{{.Path}}")[0]
	appPkg := module + "/internal/app"

	for _, dep := range goList(t, "-deps", "-f", "{{.ImportPath}}", "./...", "../resp/...") {
		if dep == appPkg || strings.HasPrefix(dep, appPkg+"/") || strings.HasPrefix(dep, mcpModulePrefix) {
			t.Errorf("internal/laravel or internal/resp depends on %s", dep)
		}
	}
}
