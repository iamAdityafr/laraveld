package devconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	placeholderHost = "{host}"
	placeholderPort = "{port}"
)

// ErrEmptyCommand is a command with no program to run.
var ErrEmptyCommand = errors.New("empty command")

// Command is an argv: the program followed by its arguments. In
// laraveld.json it is an array of strings, or a string split into words with
// single quotes, double quotes and backslash escapes honoured; no shell is
// involved either way.
type Command []string

// ParseCommand splits s into a Command the way laraveld.json reads a command
// given as a string.
func ParseCommand(s string) (Command, error) {
	argv, err := splitArgs(s)
	if err != nil {
		return nil, fmt.Errorf("command %q: %w", s, err)
	}

	if len(argv) == 0 {
		return nil, fmt.Errorf("command %q: %w", s, ErrEmptyCommand)
	}

	return argv, nil
}

// UnmarshalJSON accepts both the array and the string form.
func (c *Command) UnmarshalJSON(raw []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte{doubleQuote}) {
		var s string

		err := json.Unmarshal(raw, &s)
		if err != nil {
			return fmt.Errorf("command: %w", err)
		}

		parsed, err := ParseCommand(s)
		if err != nil {
			return err
		}

		*c = parsed

		return nil
	}

	var argv []string

	err := json.Unmarshal(raw, &argv)
	if err != nil {
		return fmt.Errorf("command: %w", err)
	}

	if len(argv) == 0 {
		return ErrEmptyCommand
	}

	*c = argv

	return nil
}

// Expand returns the command with every {host} and {port} replaced.
func (c Command) Expand(host string, port int) Command {
	replacer := strings.NewReplacer(placeholderHost, host, placeholderPort, strconv.Itoa(port))

	expanded := make(Command, len(c))
	for i, arg := range c {
		expanded[i] = replacer.Replace(arg)
	}

	return expanded
}
