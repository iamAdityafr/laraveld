package devconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/stubbedev/laraveld/version"
)

const (
	// FileName is the project's committed configuration file.
	FileName = fileStem + fileExt

	fileStem = version.Name
	fileExt  = ".json"
	localEnv = "local"
)

var (
	// ErrInvalidEnv is an environment name that cannot name an overlay file.
	ErrInvalidEnv = errors.New("environment name must not contain a path separator")

	errUnknownKey = errors.New("unknown key")
)

// Error is a configuration file that is not valid laraveld.json.
type Error struct {
	// File is the path of the offending file; empty for a value not read
	// from one.
	File string
	// Pointer is the JSON pointer of the offending value; empty for the
	// whole document.
	Pointer string
	// Err says what is wrong.
	Err error
}

// Error says which file, where in it, and what is wrong.
func (e *Error) Error() string {
	location := slices.DeleteFunc([]string{e.File, e.Pointer}, func(part string) bool { return part == "" })

	return strings.Join(append(location, e.Err.Error()), ": ")
}

// Unwrap returns Err.
func (e *Error) Unwrap() error { return e.Err }

// Load reads laraveld.json from root, then laraveld.<envName>.json when
// envName is set, then laraveld.local.json, merging each over the previous
// one: objects merge key by key, arrays and scalars replace. It returns the
// result over Defaults and the files it read. Missing files are skipped;
// without any, Load returns Defaults. Every queue group must be valid after
// each file, so an error names the file that made it invalid.
func Load(root, envName string) (Config, []string, error) {
	names, err := fileNames(envName)
	if err != nil {
		return Config{}, nil, err
	}

	schema, err := compiled()
	if err != nil {
		return Config{}, nil, err
	}

	var (
		merged any
		read   []string
	)

	cfg := Defaults()

	for _, name := range names {
		var doc any

		path := filepath.Join(root, name)

		doc, err = readFile(schema, path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return Config{}, nil, err
		}

		merged = merge(merged, doc)

		read = append(read, path)

		cfg, err = decode(merged)
		if err != nil {
			return Config{}, nil, fmt.Errorf("decode %s: %w", strings.Join(read, ", "), err)
		}

		err = validateGroups(cfg.Queue.Groups, path)
		if err != nil {
			return Config{}, nil, err
		}
	}

	return cfg, read, nil
}

func validateGroups(groups map[string]Group, file string) error {
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		err := groups[name].Validate()

		groupErr, invalid := errors.AsType[*Error](err)
		if invalid {
			return &Error{File: file, Pointer: pointerChild(groupsPointer, name) + groupErr.Pointer, Err: groupErr.Err}
		}

		if err != nil {
			return fmt.Errorf("queue group %q: %w", name, err)
		}
	}

	return nil
}

func fileNames(envName string) ([]string, error) {
	local := envFileName(localEnv)

	if envName == "" || envName == localEnv {
		return []string{FileName, local}, nil
	}

	err := CheckEnvName(envName)
	if err != nil {
		return nil, err
	}

	return []string{FileName, envFileName(envName), local}, nil
}

// CheckEnvName returns an error wrapping ErrInvalidEnv unless envName is empty
// or can name the overlay files of an environment.
func CheckEnvName(envName string) error {
	if envName != "" && filepath.Base(envName) != envName {
		return fmt.Errorf("%w: %q", ErrInvalidEnv, envName)
	}

	return nil
}

func envFileName(envName string) string {
	return fileStem + "." + envName + fileExt
}

func readFile(schema *compiledSchema, path string) (any, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: reading the project's own config file is the point
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var doc any

	err = json.Unmarshal(raw, &doc)
	if err != nil {
		return nil, &Error{File: path, Pointer: "", Err: syntaxError(raw, err)}
	}

	err = newValidation(schema, path).check(schema.root, doc, "")
	if err != nil {
		return nil, err
	}

	return doc, nil
}

func syntaxError(raw []byte, err error) error {
	syntax, ok := errors.AsType[*json.SyntaxError](err)
	if !ok {
		return err
	}

	before := raw[:max(syntax.Offset-1, 0)]
	line := bytes.Count(before, []byte{'\n'}) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')

	return fmt.Errorf("line %d, column %d: %w", line, column, err)
}

func merge(base, over any) any {
	baseObject, baseOK := base.(map[string]any)
	overObject, overOK := over.(map[string]any)

	if !baseOK || !overOK {
		return over
	}

	merged := maps.Clone(baseObject)
	for key, value := range overObject {
		merged[key] = merge(baseObject[key], value)
	}

	return merged
}

func decode(merged any) (Config, error) {
	cfg := Defaults()

	raw, err := json.Marshal(merged)
	if err != nil {
		return Config{}, fmt.Errorf("encode merged configuration: %w", err)
	}

	err = json.Unmarshal(raw, &cfg)
	if err != nil {
		return Config{}, fmt.Errorf("decode merged configuration: %w", err)
	}

	return cfg, nil
}

type validation struct {
	schema  *compiledSchema
	formats map[string]func(string) error
	file    string
}

func newValidation(schema *compiledSchema, file string) validation {
	return validation{schema: schema, formats: stringFormats(), file: file}
}

func (v validation) check(schema *jsonschema.Schema, value any, pointer string) error {
	if schema == nil {
		return nil
	}

	err := v.checkChildren(schema, value, pointer)
	if err != nil {
		return err
	}

	err = v.checkFormat(schema, value)
	if err != nil {
		return v.fail(pointer, err)
	}

	err = v.schema.resolved[schema].Validate(value)
	if err != nil {
		return v.fail(pointer, innermost(err))
	}

	return nil
}

func (v validation) checkFormat(schema *jsonschema.Schema, value any) error {
	text, isString := value.(string)
	format, hasFormat := v.formats[schema.Format]

	if !isString || !hasFormat {
		return nil
	}

	return format(text)
}

func (v validation) checkChildren(schema *jsonschema.Schema, value any, pointer string) error {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			child := pointerChild(pointer, key)

			property, err := propertySchema(schema, key)
			if err != nil {
				return v.fail(child, err)
			}

			err = v.check(property, typed[key], child)
			if err != nil {
				return err
			}
		}
	case []any:
		for index, item := range typed {
			err := v.check(schema.Items, item, pointerChild(pointer, strconv.Itoa(index)))
			if err != nil {
				return err
			}
		}
	default:
	}

	return nil
}

func pointerChild(parent, token string) string {
	return parent + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(token)
}

func propertySchema(schema *jsonschema.Schema, key string) (*jsonschema.Schema, error) {
	property, ok := schema.Properties[key]
	if ok {
		return property, nil
	}

	if schema.Properties != nil {
		valid := strings.Join(slices.Sorted(maps.Keys(schema.Properties)), ", ")

		return nil, fmt.Errorf("%w %q; valid keys: %s", errUnknownKey, key, valid)
	}

	return schema.AdditionalProperties, nil
}

func (v validation) fail(pointer string, err error) error {
	return &Error{File: v.file, Pointer: pointer, Err: err}
}

func innermost(err error) error {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return err
		}

		err = inner
	}
}
