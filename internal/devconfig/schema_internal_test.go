package devconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckedInSchemaMatchesTypes(t *testing.T) {
	t.Parallel()

	generated, err := SchemaJSON()
	if err != nil {
		t.Fatal(err)
	}

	checkedIn, err := os.ReadFile(filepath.Join("..", "..", SchemaFile))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(generated, checkedIn) {
		t.Errorf("%s is out of date with the devconfig types; run `just sync-schema`", SchemaFile)
	}
}
