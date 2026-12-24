package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	promptlib "github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/api"

	validator "github.com/santhosh-tekuri/jsonschema/v6"
)

// requestVariablesLayer names the caller's template variables in the layer trace.
const requestVariablesLayer = "request variables"

func PromptFormSchema(detail PromptDetail) (map[string]any, error) {
	raw, err := promptInputSchema(detail)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		names, err := promptlib.Load(detail.Content).InputVariables()
		if err != nil {
			return nil, err
		}
		properties := map[string]any{}
		_, fanOut := detail.Metadata["fanout"]
		for _, name := range names {
			if fanOut && (name == "item" || name == "itemJSON") {
				continue
			}
			properties[name] = map[string]any{"type": "string"}
		}
		return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}, nil
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	return schema, nil
}

// promptVariables is a render's template data plus the prompt's own variable
// layers — its input defaults and the request's variables — which join the
// spec stack so the resolved spec and its provenance explain every value.
type promptVariables struct {
	Values map[string]any
	Layers []api.SpecLayer
}

// defaultPromptVariables composes template data the way every other spec field
// composes: the Variables of layers (presets, the host, the request spec), then
// the prompt's input.default and input-schema property defaults, then the
// request's variables, last one wins. The result is validated against the
// prompt's declared input schema; a prompt without one declares no contract, so
// its variables pass as given. Variables only a preset or the host contributes
// and the schema does not declare are outside the prompt's contract: they reach
// the template data but are not validated, so a strict schema
// (additionalProperties: false) still runs under a host that offers extras. An
// undeclared key the request supplies is validated, and refused by a strict
// schema.
func defaultPromptVariables(detail PromptDetail, layers []api.SpecLayer, supplied map[string]any) (promptVariables, error) {
	variables, err := composePromptVariables(detail, layers, supplied)
	if err != nil {
		return promptVariables{}, err
	}
	schema, err := compilePromptInputSchema(detail)
	if err != nil || schema == nil {
		return variables, err
	}
	if err := validatePromptInput(schema, contractVariables(schema, detail, variables.Values, layers, supplied)); err != nil {
		return promptVariables{}, err
	}
	return variables, nil
}

// contractVariables drops from values the keys the input schema does not
// declare anywhere (see schemaDeclares) and that neither the request nor the
// prompt's input.default supplied.
func contractVariables(schema *validator.Schema, detail PromptDetail, values map[string]any, layers []api.SpecLayer, supplied map[string]any) map[string]any {
	owned := func(key string) bool {
		if schemaDeclares(schema, key, map[*validator.Schema]bool{}) {
			return true
		}
		if _, ok := supplied[key]; ok {
			return true
		}
		if _, ok := detail.InputDefault[key]; ok {
			return true
		}
		return slices.ContainsFunc(layers, func(layer api.SpecLayer) bool {
			_, ok := layer.Spec.Variables[key]
			return ok && layer.Source == api.SpecLayerSourceRequest
		})
	}
	contract := make(map[string]any, len(values))
	for key, value := range values {
		if owned(key) {
			contract[key] = value
		}
	}
	return contract
}

// schemaDeclares reports whether the compiled input schema names key as a
// top-level variable: in properties, patternProperties, required or the
// dependent keywords (draft-07 dependencies too), directly or through $ref, $dynamicRef, allOf, anyOf,
// oneOf and if/then/else. Nested object properties are not variables and
// `not` declares nothing.
func schemaDeclares(schema *validator.Schema, key string, seen map[*validator.Schema]bool) bool {
	if schema == nil || seen[schema] {
		return false
	}
	seen[schema] = true
	if _, ok := schema.Properties[key]; ok {
		return true
	}
	if _, ok := schema.DependentSchemas[key]; ok {
		return true
	}
	if _, ok := schema.DependentRequired[key]; ok || slices.Contains(schema.Required, key) {
		return true
	}
	for pattern := range schema.PatternProperties {
		if pattern.MatchString(key) {
			return true
		}
	}
	for _, names := range schema.DependentRequired {
		if slices.Contains(names, key) {
			return true
		}
	}
	nested := append([]*validator.Schema{schema.Ref, schema.RecursiveRef, schema.If, schema.Then, schema.Else}, schema.AllOf...)
	nested = append(append(nested, schema.AnyOf...), schema.OneOf...)
	if schema.DynamicRef != nil {
		nested = append(nested, schema.DynamicRef.Ref)
	}
	nested = append(nested, slices.Collect(maps.Values(schema.DependentSchemas))...)
	for name, dependency := range schema.Dependencies {
		switch dependency := dependency.(type) {
		case []string:
			if name == key || slices.Contains(dependency, key) {
				return true
			}
		case *validator.Schema:
			if name == key {
				return true
			}
			nested = append(nested, dependency)
		}
	}
	return slices.ContainsFunc(nested, func(child *validator.Schema) bool { return schemaDeclares(child, key, seen) })
}

// composePromptVariables is defaultPromptVariables without the input-schema
// check, for callers that inspect the authored spec and never run it.
func composePromptVariables(detail PromptDetail, layers []api.SpecLayer, supplied map[string]any) (promptVariables, error) {
	defaults, err := promptInputDefaults(detail)
	if err != nil {
		return promptVariables{}, err
	}
	var own []api.SpecLayer
	if len(defaults) > 0 {
		own = append(own, api.PromptSpecLayer(promptLayerName(detail)+" input defaults", variablesSpec(defaults)))
	}
	if len(supplied) > 0 {
		own = append(own, api.RequestSpecLayer(requestVariablesLayer, variablesSpec(supplied)))
	}
	stack := make([]api.SpecLayer, 0, len(layers)+len(own))
	for _, layer := range layers {
		if len(layer.Spec.Variables) > 0 {
			layer.Spec = variablesSpec(layer.Spec.Variables)
			stack = append(stack, layer)
		}
	}
	composed, err := api.ComposeSpecLayers(api.ResolveSpecOptions{Layers: append(stack, own...)})
	if err != nil {
		return promptVariables{}, fmt.Errorf("prompt variables: %w", err)
	}
	values := composed.Spec.Variables
	if values == nil {
		values = map[string]any{}
	}
	return promptVariables{Values: values, Layers: own}, nil
}

func promptLayerName(detail PromptDetail) string {
	if detail.ID == "" {
		return "prompt"
	}
	return detail.ID
}

// variablesSpec carries values as a spec whose every variable is explicitly
// present, so an empty string or false still replaces an inherited default.
func variablesSpec(values map[string]any) api.Spec {
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	paths := make([]string, 0, len(values))
	for name := range values {
		paths = append(paths, "/variables/"+escape.Replace(name))
	}
	return api.Spec{Variables: maps.Clone(values)}.WithExplicit(paths...)
}

// promptInputDefaults are the declared input schema's property defaults with
// the prompt's input.default layered over them.
func promptInputDefaults(detail PromptDetail) (map[string]any, error) {
	defaults := map[string]any{}
	raw, err := promptInputSchema(detail)
	if err != nil || raw == nil {
		maps.Copy(defaults, detail.InputDefault)
		return defaults, err
	}
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("prompt %s: input schema properties: %w", detail.ID, err)
	}
	for name, property := range schema.Properties {
		if value, ok := property["default"]; ok {
			defaults[name] = value
		}
	}
	maps.Copy(defaults, detail.InputDefault)
	return defaults, nil
}

// compilePromptInputSchema compiles the prompt's declared input schema, or
// returns nil when the prompt declares none.
func compilePromptInputSchema(detail PromptDetail) (*validator.Schema, error) {
	raw, err := promptInputSchema(detail)
	if err != nil || raw == nil {
		return nil, err
	}
	schema, err := validator.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("prompt %s: input schema: %w", detail.ID, err)
	}
	compiler := validator.NewCompiler()
	if err := compiler.AddResource("urn:captain:prompt-input", schema); err != nil {
		return nil, err
	}
	compiled, err := compiler.Compile("urn:captain:prompt-input")
	if err != nil {
		return nil, fmt.Errorf("prompt %s: input schema: %w", detail.ID, err)
	}
	return compiled, nil
}

func validatePromptInput(compiled *validator.Schema, values map[string]any) error {
	data, err := json.Marshal(values)
	if err != nil {
		return fmt.Errorf("encode prompt variables: %w", err)
	}
	normalized, err := validator.UnmarshalJSON(strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	if err := compiled.Validate(normalized); err != nil {
		return fmt.Errorf("prompt variables: %w", err)
	}
	return nil
}
