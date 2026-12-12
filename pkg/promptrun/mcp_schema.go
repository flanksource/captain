package promptrun

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/flanksource/captain/pkg/api"
)

// closedCatalogSchema is the catalog tool's input schema as exposed: its root
// $ref resolved, the pinned keys removed from its properties and required list,
// and additionalProperties false. It returns the exposed properties too. A
// pinned key the tool does not take is refused rather than passed through to
// fail later.
func closedCatalogSchema(definition api.ToolDefinition, pinned map[string]any) (map[string]any, map[string]any, error) {
	schema, err := resolveRootRef(definition.InputSchema)
	if err != nil {
		return nil, nil, fmt.Errorf("catalog tool %q: %w", definition.Name, err)
	}
	properties, _ := schema["properties"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(pinned)) {
		if _, ok := properties[key]; !ok {
			return nil, nil, fmt.Errorf("set key %q is not an input of catalog tool %q", key, definition.Name)
		}
	}
	properties = maps.Clone(properties)
	if properties == nil {
		properties = map[string]any{}
	}
	for key := range pinned {
		delete(properties, key)
	}
	schema["properties"], schema["additionalProperties"] = properties, false
	if required, ok := schema["required"]; ok {
		kept, err := withoutPinned(required, pinned)
		if err != nil {
			return nil, nil, fmt.Errorf("catalog tool %q: %w", definition.Name, err)
		}
		schema["required"] = kept
	}
	return schema, properties, nil
}

// resolveRootRef returns a copy of schema whose root $ref chain is inlined, so
// the exposed properties and required list are the ones the tool takes. Only
// local JSON-pointer refs (#/...) resolve. The document root's $defs and
// definitions stay as they are, so every nested #/... ref still resolves
// against the original document; the target's own $defs and definitions are
// only reachable through pointers into the root's, so they are not copied up.
// A keyword both the root and its target set, a ref cycle or a remote ref is
// refused.
func resolveRootRef(schema map[string]any) (map[string]any, error) {
	resolved := maps.Clone(schema)
	if resolved == nil {
		resolved = map[string]any{"type": "object"}
	}
	seen := map[string]bool{}
	for {
		raw, ok := resolved["$ref"]
		if !ok {
			return resolved, nil
		}
		ref, isString := raw.(string)
		if !isString || seen[ref] {
			return nil, fmt.Errorf("input schema $ref %v is not a string or forms a cycle", raw)
		}
		seen[ref] = true
		target, err := localPointer(schema, ref)
		if err != nil {
			return nil, err
		}
		delete(resolved, "$ref")
		for key, value := range target {
			if key == "$defs" || key == "definitions" {
				continue
			}
			if _, set := resolved[key]; set {
				return nil, fmt.Errorf("input schema sets %q both at the root and in its $ref %q", key, ref)
			}
			resolved[key] = value
		}
	}
}

func localPointer(document map[string]any, ref string) (map[string]any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("input schema $ref %q is not a local JSON pointer", ref)
	}
	unescape := strings.NewReplacer("~1", "/", "~0", "~")
	node := document
	for _, token := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		next, ok := node[unescape.Replace(token)].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("input schema $ref %q does not resolve to a schema object", ref)
		}
		node = next
	}
	return node, nil
}

func withoutPinned(required any, pinned map[string]any) (any, error) {
	switch names := required.(type) {
	case []string:
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { _, ok := pinned[name]; return ok }), nil
	case []any:
		return slices.DeleteFunc(slices.Clone(names), func(name any) bool { key, _ := name.(string); _, ok := pinned[key]; return ok }), nil
	}
	return nil, fmt.Errorf("input schema required must be a list of names, got %T", required)
}

// compileCatalogSchema compiles the catalog tool's own input schema, the one a
// call must satisfy once its pinned values are merged in.
func compileCatalogSchema(exposed string, schema map[string]any) (*jsonschema.Schema, error) {
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	document, err := jsonDocument(schema)
	if err != nil {
		return nil, fmt.Errorf("mcp catalog tool %q schema: %w", exposed, err)
	}
	compiler := jsonschema.NewCompiler()
	url := "mem:///captain/mcp-catalog-tools/" + exposed + "/input-schema.json"
	if err := compiler.AddResource(url, document); err != nil {
		return nil, fmt.Errorf("mcp catalog tool %q schema: %w", exposed, err)
	}
	compiled, err := compiler.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("mcp catalog tool %q schema: %w", exposed, err)
	}
	return compiled, nil
}

func validateCatalogInput(exposed string, compiled *jsonschema.Schema, input map[string]any) error {
	document, err := jsonDocument(input)
	if err != nil {
		return fmt.Errorf("mcp catalog tool %q input: %w", exposed, err)
	}
	if err := compiled.Validate(document); err != nil {
		return fmt.Errorf("mcp catalog tool %q input is invalid: %w", exposed, err)
	}
	return nil
}

func jsonDocument(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}
