// Command laraveld is tooling for local Laravel development and an MCP server
// that exposes it. All logic lives in internal; this is just the entrypoint.
package main

import (
	"os"

	"github.com/stubbedev/laraveld/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
