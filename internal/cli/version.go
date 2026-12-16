package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/stubbedev/laraveld/version"
)

type versionResult struct {
	Version string `json:"version"`
}

func newVersionCmd(env *Env) *cobra.Command {
	cmd := new(cobra.Command)
	cmd.Use = "version"
	cmd.Short = "Print the " + programName + " version"
	cmd.Example = "  " + programName + " version\n  " + programName + " version --json"
	cmd.Args = noArgs
	cmd.RunE = func(*cobra.Command, []string) error {
		return env.Output().Result(versionResult{Version: version.Version}, func(w io.Writer) {
			_, _ = fmt.Fprintln(w, versionString())
		})
	}

	return cmd
}

func versionString() string {
	return programName + " " + version.Version
}
