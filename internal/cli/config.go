package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/stubbedev/laraveld/internal/devconfig"
	"github.com/stubbedev/laraveld/internal/serve"
	"github.com/stubbedev/laraveld/internal/ws"
)

const (
	configName   = "config"
	checkFlag    = "check"
	schemaFlag   = "schema"
	configIndent = "  "
)

var errCheckAndSchema = errors.New("--" + checkFlag + " and --" + schemaFlag + " cannot be combined")

type configFlags struct {
	check  bool
	schema bool
}

type effectiveConfig struct {
	devconfig.Config

	Serve detectedServe `json:"serve"`
	WS    detectedWS    `json:"ws"`
	Files []string      `json:"files"`
}

type detectedServe struct {
	devconfig.Serve
	detection

	Server string `json:"server"`
}

type detectedWS struct {
	devconfig.WS
	detection

	Server string `json:"server,omitzero"`
}

type detection struct {
	DetectedFrom string `json:"detected_from,omitzero"`
	Error        string `json:"error,omitzero"`
}

func newConfigCmd(env *Env) *cobra.Command {
	var flags configFlags

	cmd := new(cobra.Command)
	cmd.Use = configName
	cmd.Short = "Print the effective " + devconfig.FileName + " with detection"
	cmd.Long = "Print the configuration every command runs with, as JSON: " + devconfig.FileName + ", the --env " +
		"overlay and the local overlay merged over the defaults, the server serve and ws would pick and what " +
		"decided it, and the files read. Nothing is started.\n\n" +
		"--" + checkFlag + " only validates the files and exits 0, or 2 with the file and JSON pointer of the " +
		"first error. --" + schemaFlag + " prints the JSON schema the files are validated against."
	cmd.Example = "  " + programName + " " + configName + "\n" +
		"  " + programName + " " + configName + " --env testing\n" +
		"  " + programName + " " + configName + " --" + checkFlag + "\n" +
		"  " + programName + " " + configName + " --" + schemaFlag + " > " + devconfig.SchemaFile
	cmd.Args = noArgs
	cmd.RunE = func(cmd *cobra.Command, _ []string) error { return flags.run(cmd, env) }

	flags.register(cmd.Flags())

	return cmd
}

func (f *configFlags) register(flags *pflag.FlagSet) {
	flags.BoolVar(&f.check, checkFlag, false, "only validate the configuration files; exit 0 or 2")
	flags.BoolVar(&f.schema, schemaFlag, false, "print the JSON schema of "+devconfig.FileName)
}

func (f *configFlags) run(cmd *cobra.Command, env *Env) error {
	switch {
	case f.check && f.schema:
		return usageError(cmd, errCheckAndSchema)
	case f.schema:
		return printSchema(env)
	case f.check:
		return checkConfig(env)
	default:
		return printConfig(cmd, env)
	}
}

func printSchema(env *Env) error {
	schema, err := devconfig.SchemaJSON()
	if err != nil {
		return fmt.Errorf("generate the schema: %w", err)
	}

	return env.Output().Result(json.RawMessage(schema), func(w io.Writer) { _, _ = w.Write(schema) })
}

func checkConfig(env *Env) error {
	root, err := env.Root()
	if err != nil {
		return err
	}

	_, files, err := devconfig.Load(root, env.EnvName())
	if err != nil {
		return fmt.Errorf("load %s: %w", devconfig.FileName, err)
	}

	if len(files) == 0 {
		env.Output().Statusf("no %s; detection and defaults apply", devconfig.FileName)

		return nil
	}

	env.Output().Statusf("valid: %s", strings.Join(files, ", "))

	return nil
}

func printConfig(cmd *cobra.Command, env *Env) error {
	app, err := env.loadApp()
	if err != nil {
		return err
	}

	effective := effectiveConfig{
		Config: app.cfg,
		Serve:  detectServe(cmd.Flags(), app),
		WS:     detectWS(app),
		Files:  append([]string{}, app.files...),
	}

	indented, err := json.MarshalIndent(effective, "", configIndent)
	if err != nil {
		return fmt.Errorf("encode the configuration: %w", err)
	}

	return env.Output().Result(effective, func(w io.Writer) { _, _ = fmt.Fprintf(w, "%s\n", indented) })
}

func detectServe(flags *pflag.FlagSet, app loadedApp) detectedServe {
	server, from, err := serveServer(flags, app)

	return detectedServe{Serve: app.cfg.Serve, detection: newDetection(from, err), Server: server}
}

func serveServer(flags *pflag.FlagSet, app loadedApp) (name, from string, err error) {
	profile, reason, err := serve.Detect(app.project, app.cfg.Serve, exec.LookPath)
	if err != nil {
		return "", "", err
	}

	_, err = profile.WithOnChange(app.cfg.Serve.OnChange)
	if err != nil {
		return "", "", err
	}

	return profile.Name, joinNonEmpty(serverSource(flags, app.cfg.Serve.Server), reason), nil
}

func detectWS(app loadedApp) detectedWS {
	server, from, err := wsServer(app)

	return detectedWS{WS: app.cfg.WS, detection: newDetection(from, err), Server: server}
}

func wsServer(app loadedApp) (name, from string, err error) {
	options, err := new(wsFlags).options(app)
	if err != nil {
		return "", "", err
	}

	server, reason, err := ws.Detect(app.project, app.cfg.WS, options)
	if err != nil {
		return "", "", err
	}

	return server.Name, reason, nil
}

func newDetection(from string, err error) detection {
	if err != nil {
		return detection{DetectedFrom: "", Error: err.Error()}
	}

	return detection{DetectedFrom: from, Error: ""}
}
