package devconfig

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestCommandStringAndArrayFormsAreEqual(t *testing.T) {
	t.Parallel()

	var fromString, fromArray Command

	err := json.Unmarshal([]byte(`"frankenphp php-cli 'artisan' \"queue:work\""`), &fromString)
	if err != nil {
		t.Fatal(err)
	}

	err = json.Unmarshal([]byte(`["frankenphp", "php-cli", "artisan", "queue:work"]`), &fromArray)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(fromString, fromArray) {
		t.Errorf("string form %q, array form %q", fromString, fromArray)
	}
}

func TestCommandRejectsEmpty(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{`""`, `"  "`, `[]`} {
		var command Command

		err := json.Unmarshal([]byte(raw), &command)
		if !errors.Is(err, ErrEmptyCommand) {
			t.Errorf("%s: got %v, want %v", raw, err, ErrEmptyCommand)
		}
	}
}

func TestCommandExpand(t *testing.T) {
	t.Parallel()

	command := Command{"server", "--listen={host}:{port}", "{port}", "{other}"}
	got := command.Expand("127.0.0.1", 8080)

	want := Command{"server", "--listen=127.0.0.1:8080", "8080", "{other}"}
	if !slices.Equal(got, want) {
		t.Errorf("Expand = %q, want %q", got, want)
	}

	if command[1] != "--listen={host}:{port}" {
		t.Errorf("Expand modified its receiver: %q", command)
	}
}
