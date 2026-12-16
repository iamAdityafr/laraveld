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

const versionName = "version"

func newVersionCmd(env *Env) *cobra.Command {
	cmd := new(cobra.Command)
	cmd.Use = versionName
	cmd.Short = "Print the " + version.Name + " version"
	cmd.Example = "  " + version.Name + " " + versionName + "\n  " + version.Name + " " + versionName + " --" + jsonFlag
	cmd.Args = noArgs
	cmd.RunE = func(*cobra.Command, []string) error {
		return env.Output().Result(versionResult{Version: version.Version}, func(w io.Writer) {
			_, _ = fmt.Fprintln(w, versionString())
		})
	}

	return cmd
}

func versionString() string {
	return version.Name + " " + version.Version
}
