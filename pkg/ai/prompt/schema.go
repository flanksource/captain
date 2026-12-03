package prompt

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/api"
	"github.com/invopop/jsonschema"
)

// FrontmatterSchemaURL is where editors fetch the .prompt frontmatter schema.
const FrontmatterSchemaURL = "https://raw.githubusercontent.com/flanksource/captain/main/prompt.schema.json"

type property struct {
	name   string
	schema *jsonschema.Schema
}

// FrontmatterSchemaJSON is the JSON Schema for .prompt frontmatter, committed
// as prompt.schema.json (regenerate with `task schemas:config`). It is the
// api.Spec schema plus the keys decodeSpecFields routes elsewhere: the
// dotprompt blocks and captain's execution metadata.
func FrontmatterSchemaJSON() ([]byte, error) {
	root := api.Schema(&api.Spec{})
	spec, ok := root.Definitions["Spec"]
	if !ok {
		return nil, fmt.Errorf("api.Spec schema has no Spec definition")
	}
	yamlTags := &jsonschema.Reflector{FieldNameTag: "yaml", RequiredFromJSONSchemaTags: true}
	for _, reflected := range []*jsonschema.Schema{api.Schema(&api.Model{}), yamlTags.Reflect(&FanOut{}), yamlTags.Reflect(&HookSpec{})} {
		for name, def := range reflected.Definitions {
			root.Definitions[name] = def
		}
	}
	hooks := &jsonschema.Schema{Type: "array", Items: &jsonschema.Schema{Ref: "#/$defs/HookAction"}}
	str := func(description string) *jsonschema.Schema {
		return &jsonschema.Schema{Type: "string", Description: description}
	}
	for _, p := range []property{
		{"name", str("Prompt name shown in listings.")},
		{"description", str("One-line summary shown in listings.")},
		{"config", dotpromptBlock("dotprompt model config; applied after spec decoding, so it wins for these knobs.",
			property{"maxOutputTokens", &jsonschema.Schema{Type: "integer"}},
			property{"temperature", &jsonschema.Schema{Type: "number"}},
			property{"reasoning", str("Reasoning effort.")},
		)},
		{"input", dotpromptBlock("dotprompt input metadata: variable schema and defaults.",
			property{"schema", &jsonschema.Schema{Description: "Picoschema or JSON Schema for the template variables."}},
			property{"default", &jsonschema.Schema{Type: "object", Description: "Default variable values."}},
			property{"hooks", hooks},
		)},
		{"output", dotpromptBlock("dotprompt output declaration.",
			property{"schema", &jsonschema.Schema{Description: "Picoschema, JSON Schema, or a native TypeSafe schema for the structured response."}},
			property{"schemaType", str("Schema dialect, e.g. typesafe-schema.")},
			property{"format", str("dotprompt output format.")},
			property{"hooks", hooks},
		)},
		{"runtimes", &jsonschema.Schema{Type: "array", MinItems: ptr(uint64(2)), Description: "Parallel runtime matrix: compact model selectors or model objects.",
			Items: &jsonschema.Schema{OneOf: []*jsonschema.Schema{{Type: "string"}, {Ref: "#/$defs/Model"}}}}},
		{"fanout", &jsonschema.Schema{Ref: "#/$defs/FanOut", Description: "Run one session per item emitted by exec."}},
		{"presets", &jsonschema.Schema{Type: "array", Items: &jsonschema.Schema{Type: "string", MinLength: ptr(uint64(1))}, Description: "Runtime presets by id or name."}},
		{"runtimeProfile", &jsonschema.Schema{Type: "string", Deprecated: true, Description: "Deprecated and ignored; use presets."}},
		{"hook", &jsonschema.Schema{Ref: "#/$defs/HookSpec", Description: "Run this prompt as a hook on a captain event."}},
	} {
		spec.Properties.Set(p.name, p.schema)
	}
	root.ID = FrontmatterSchemaURL
	root.Title = ".prompt frontmatter"
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// dotpromptBlock leaves additional keys open: dotprompt owns these blocks and
// captain reads only the listed ones.
func dotpromptBlock(description string, properties ...property) *jsonschema.Schema {
	schema := &jsonschema.Schema{Type: "object", Description: description, Properties: jsonschema.NewProperties()}
	for _, p := range properties {
		schema.Properties.Set(p.name, p.schema)
	}
	return schema
}

func ptr[T any](v T) *T { return &v }
