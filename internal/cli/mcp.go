package cli

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/app"
	"github.com/stubbedev/laraveld/version"
)

const (
	mcpName         = "mcp"
	httpFlag        = "http"
	httpPathFlag    = "http-path"
	envHTTP         = "LARAVELD_HTTP"
	envHTTPAddr     = "LARAVELD_HTTP_ADDR"
	envHTTPPath     = "LARAVELD_HTTP_PATH"
	httpPathLeading = "/"
)

type mcpFlags struct {
	addr string
	path string
}

func newMCPCmd(env *Env) *cobra.Command {
	var serve mcpFlags

	cmd := new(cobra.Command)
	cmd.Use = mcpName
	cmd.Short = "Serve the MCP tools on stdio or over HTTP"
	cmd.Long = "Serve the MCP tools to an MCP client: on stdin/stdout by default, or over Streamable HTTP with " +
		"--" + httpFlag + ".\nOver HTTP, a client names its Laravel app per request with the X-Mcp-Root header.\n\n" +
		"Without the flags, " + envHTTPAddr + " (an address) or a truthy " + envHTTP + " switch HTTP on, and " +
		envHTTPPath + " sets its path."
	cmd.Example = "  " + version.Name + " " + mcpName + "\n" +
		"  " + version.Name + " " + mcpName + " --" + httpFlag + "\n" +
		"  " + version.Name + " " + mcpName + " --" + httpFlag + "=0.0.0.0:9000 --" + httpPathFlag + "=/laravel"
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return serve.run(cmd.Context(), env) }

	serve.register(cmd.Flags())

	return cmd
}

func (f *mcpFlags) register(flags *pflag.FlagSet) {
	flags.StringVar(&f.addr, httpFlag, "",
		"serve over HTTP: bare on "+app.DefaultHTTPAddr+", or --"+httpFlag+"=host:port")
	flags.Lookup(httpFlag).NoOptDefVal = app.DefaultHTTPAddr
	flags.StringVar(&f.path, httpPathFlag, "", "HTTP endpoint path (default "+app.DefaultHTTPPath+")")
}

func (f *mcpFlags) requested(getenv func(string) string) bool {
	_, ok := f.endpoint(getenv)

	return ok
}

func (f *mcpFlags) run(ctx context.Context, env *Env) error {
	endpoint, ok := f.endpoint(env.process.getenv)
	if ok {
		endpoint.Listening = func(url string) { env.Output().Statusf("listening on %s (MCP Streamable HTTP)", url) }

		return env.process.serveMCP(ctx, endpoint)
	}

	return env.process.serveMCP(ctx, app.Stdio{In: env.process.stdin, Out: env.process.stdout})
}

func (f *mcpFlags) endpoint(getenv func(string) string) (app.HTTP, bool) {
	addr := cmp.Or(f.addr, getenv(envHTTPAddr))
	if addr == "" && truthy(getenv(envHTTP)) {
		addr = app.DefaultHTTPAddr
	}

	if addr == "" {
		return app.HTTP{Addr: "", Path: "", Listening: nil}, false
	}

	path := cmp.Or(f.path, getenv(envHTTPPath), app.DefaultHTTPPath)
	if !strings.HasPrefix(path, httpPathLeading) {
		path = httpPathLeading + path
	}

	return app.HTTP{Addr: addr, Path: path, Listening: nil}, true
}

func truthy(value string) bool {
	return slices.Contains([]string{"1", "true", "yes", "on"}, strings.ToLower(strings.TrimSpace(value)))
}
