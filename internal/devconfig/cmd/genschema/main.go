// Command genschema writes the JSON schema of laraveld.json to
// devconfig.SchemaFile, relative to the working directory.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/stubbedev/laraveld/internal/devconfig"
)

const schemaPerm = 0o644

func main() {
	err := writeSchema(devconfig.SchemaFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "genschema:", err)
		os.Exit(1)
	}
}

func writeSchema(target string) error {
	schema, err := devconfig.SchemaJSON()
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(target), filepath.Base(target)+".*")
	if err != nil {
		return fmt.Errorf("create temp file for %s: %w", target, err)
	}

	defer func() { _ = os.Remove(tmp.Name()) }()

	_, err = tmp.Write(schema)
	if err != nil {
		_ = tmp.Close()

		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}

	err = tmp.Chmod(schemaPerm)
	if err != nil {
		_ = tmp.Close()

		return fmt.Errorf("chmod %s: %w", tmp.Name(), err)
	}

	err = tmp.Close()
	if err != nil {
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}

	err = os.Rename(tmp.Name(), target)
	if err != nil {
		return fmt.Errorf("rename %s to %s: %w", tmp.Name(), target, err)
	}

	return nil
}
