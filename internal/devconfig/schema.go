package devconfig

import (
	"encoding/json"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// SchemaFile is where the generated schema is checked in, relative to
	// the repository root.
	SchemaFile = "schemas/laraveld.schema.json"
	// SchemaURL is the $schema value a laraveld.json points editors at.
	SchemaURL = "https://raw.githubusercontent.com/stubbedev/laraveld/master/" + SchemaFile

	schemaDraft       = "https://json-schema.org/draft/2020-12/schema"
	schemaKey         = "$schema"
	schemaIndent      = "  "
	formatCommand     = "laraveld-command"
	formatDuration    = "go-duration"
	jsonTypeString    = "string"
	jsonTypeArray     = "array"
	commandMinItems   = 1
	schemaTitle       = FileName
	schemaDescription = "Optional per-project settings of laraveld; every key has a default."
)

type compiledSchema struct {
	root     *jsonschema.Schema
	resolved map[*jsonschema.Schema]*jsonschema.Resolved
	encoded  []byte
}

//nolint:gochecknoglobals // the schema is derived from the types once per process
var compiled = sync.OnceValues(compileSchema)

// SchemaJSON returns the JSON schema of laraveld.json, generated from Config.
func SchemaJSON() ([]byte, error) {
	schema, err := compiled()
	if err != nil {
		return nil, err
	}

	return slices.Clone(schema.encoded), nil
}

func compileSchema() (*compiledSchema, error) {
	root, err := buildSchema()
	if err != nil {
		return nil, err
	}

	resolved := map[*jsonschema.Schema]*jsonschema.Resolved{}

	for node := range walkSchema(root) {
		resolved[node], err = node.Resolve(nil)
		if err != nil {
			return nil, fmt.Errorf("resolve laraveld.json schema: %w", err)
		}
	}

	encoded, err := json.MarshalIndent(root, "", schemaIndent)
	if err != nil {
		return nil, fmt.Errorf("encode laraveld.json schema: %w", err)
	}

	return &compiledSchema{root: root, resolved: resolved, encoded: append(encoded, '\n')}, nil
}

func buildSchema() (*jsonschema.Schema, error) {
	types := leafSchemas()

	group, err := jsonschema.For[Group](&jsonschema.ForOptions{IgnoreInvalidTypes: false, TypeSchemas: types})
	if err != nil {
		return nil, fmt.Errorf("generate queue group schema: %w", err)
	}

	err = applyDefaults(group, DefaultGroup())
	if err != nil {
		return nil, err
	}

	types[reflect.TypeFor[Group]()] = group

	root, err := jsonschema.For[Config](&jsonschema.ForOptions{IgnoreInvalidTypes: false, TypeSchemas: types})
	if err != nil {
		return nil, fmt.Errorf("generate laraveld.json schema: %w", err)
	}

	err = applyDefaults(root, Defaults())
	if err != nil {
		return nil, err
	}

	root.Schema = schemaDraft
	root.ID = SchemaURL
	root.Title = schemaTitle
	root.Description = schemaDescription
	schemaProperty := stringSchema()
	schemaProperty.Description = "The schema of this file."
	root.Properties[schemaKey] = schemaProperty
	root.PropertyOrder = slices.Insert(root.PropertyOrder, 0, schemaKey)

	return root, nil
}

func leafSchemas() map[reflect.Type]*jsonschema.Schema {
	duration := stringSchema()
	duration.Format = formatDuration

	command := new(jsonschema.Schema)
	command.Types = []string{jsonTypeString, jsonTypeArray}
	command.Format = formatCommand
	command.Items = stringSchema()
	command.MinItems = jsonschema.Ptr(commandMinItems)

	return map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[Server]():   enumSchema(ServerAuto, ServerOctane, ServerArtisan, ServerFrankenPHP, ServerCommand),
		reflect.TypeFor[OnChange](): enumSchema(OnChangeAuto, OnChangeRestart, OnChangeReload, OnChangeNone),
		reflect.TypeFor[Duration](): duration,
		reflect.TypeFor[Command]():  command,
	}
}

func stringSchema() *jsonschema.Schema {
	schema := new(jsonschema.Schema)
	schema.Type = jsonTypeString

	return schema
}

func enumSchema[T ~string](values ...T) *jsonschema.Schema {
	schema := stringSchema()

	schema.Enum = make([]any, len(values))
	for i, v := range values {
		schema.Enum[i] = string(v)
	}

	return schema
}

func stringFormats() map[string]func(string) error {
	return map[string]func(string) error{
		formatCommand: func(s string) error {
			_, err := ParseCommand(s)

			return err
		},
		formatDuration: func(s string) error {
			_, err := parseDuration(s)

			return err
		},
	}
}

func applyDefaults(schema *jsonschema.Schema, defaults any) error {
	raw, err := json.Marshal(defaults)
	if err != nil {
		return fmt.Errorf("encode defaults %T: %w", defaults, err)
	}

	var value any

	err = json.Unmarshal(raw, &value)
	if err != nil {
		return fmt.Errorf("decode defaults %T: %w", defaults, err)
	}

	return annotateDefaults(schema, value)
}

func annotateDefaults(schema *jsonschema.Schema, defaults any) error {
	object, ok := defaults.(map[string]any)
	if !ok {
		return nil
	}

	for name, property := range schema.Properties {
		value, found := object[name]
		if !found {
			continue
		}

		schema.Required = slices.DeleteFunc(schema.Required, func(r string) bool { return r == name })

		err := annotateDefault(property, value)
		if err != nil {
			return fmt.Errorf("default of %q: %w", name, err)
		}
	}

	return nil
}

func annotateDefault(property *jsonschema.Schema, value any) error {
	switch value.(type) {
	case nil:
		return nil
	case map[string]any:
		return annotateDefaults(property, value)
	default:
		raw, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode %v: %w", value, err)
		}

		property.Default = raw

		return nil
	}
}

func walkSchema(root *jsonschema.Schema) iter.Seq[*jsonschema.Schema] {
	return func(yield func(*jsonschema.Schema) bool) {
		var visit func(*jsonschema.Schema) bool

		visit = func(node *jsonschema.Schema) bool {
			if node == nil {
				return true
			}

			if !yield(node) {
				return false
			}

			for _, property := range node.Properties {
				if !visit(property) {
					return false
				}
			}

			return visit(node.AdditionalProperties) && visit(node.Items)
		}

		visit(root)
	}
}
