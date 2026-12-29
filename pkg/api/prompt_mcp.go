package api

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/invopop/jsonschema"
	"gopkg.in/yaml.v3"
)

// PromptMCP selects tools from a tool catalog the calling host provides
// in-process (a chat session's command tree, say), keyed in Spec.MCP by the
// catalog's name. It only selects: the catalog owns the tools' behaviour and
// permission model, and a host that does not provide the catalog fails the run.
type PromptMCP struct {
	// MaxResultTokens caps each tool response at this estimated number of tokens.
	MaxResultTokens int `json:"maxResultTokens,omitempty" yaml:"maxResultTokens,omitempty" jsonschema:"minimum=0"`
	// Set pins arguments on every listed tool: each key is removed from the
	// exposed input schema and forced onto every call. An entry's own Set
	// wins over it key by key.
	Set map[string]any `json:"set,omitempty" yaml:"set,omitempty"`
	// Tools is the allowlist, keyed by the name the agent sees.
	Tools map[string]PromptMCPTool `json:"tools" yaml:"tools"`
}

// PromptMCPTool is one exposed tool: a bare policy string (allow|ask|deny)
// for the catalog tool of the same name, or an alias object exposing Tool
// under the entry's name with its own pinned Set, Permission and Description.
type PromptMCPTool struct {
	// Tool is the catalog tool the entry exposes; empty means the entry's name.
	Tool string         `json:"tool,omitempty" yaml:"tool,omitempty"`
	Set  map[string]any `json:"set,omitempty" yaml:"set,omitempty"`
	// Permission overrides the catalog's own answer for this exposed name;
	// empty keeps the catalog's.
	Permission  ToolPolicy `json:"permission,omitempty" yaml:"permission,omitempty"`
	Description string     `json:"description,omitempty" yaml:"description,omitempty"`
}

type promptMCPToolObject PromptMCPTool

func (t PromptMCPTool) policyOnly() bool {
	return t.Tool == "" && len(t.Set) == 0 && t.Description == ""
}

func (t PromptMCPTool) MarshalJSON() ([]byte, error) {
	if t.policyOnly() && t.Permission != "" {
		return json.Marshal(t.Permission)
	}
	return json.Marshal(promptMCPToolObject(t))
}

func (t PromptMCPTool) MarshalYAML() (any, error) {
	if t.policyOnly() && t.Permission != "" {
		return string(t.Permission), nil
	}
	return promptMCPToolObject(t), nil
}

func (t *PromptMCPTool) UnmarshalJSON(data []byte) error {
	var policy string
	if json.Unmarshal(data, &policy) == nil {
		*t = PromptMCPTool{Permission: ToolPolicy(policy)}
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var object promptMCPToolObject
	if err := decoder.Decode(&object); err != nil {
		return fmt.Errorf("mcp tool entry must be a policy (allow|ask|deny) or {tool, set, permission, description}: %w", err)
	}
	*t = PromptMCPTool(object)
	return nil
}

func (t *PromptMCPTool) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		*t = PromptMCPTool{Permission: ToolPolicy(value.Value)}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: mcp tool entry must be a policy (allow|ask|deny) or {tool, set, permission, description}", value.Line)
	}
	for _, key := range mappingKeys(value) {
		switch key.Value {
		case "tool", "set", "permission", "description":
		default:
			return fmt.Errorf("line %d: field %s not found in mcp tool entry; want tool, set, permission or description", key.Line, key.Value)
		}
	}
	var object promptMCPToolObject
	if err := value.Decode(&object); err != nil {
		return err
	}
	*t = PromptMCPTool(object)
	return nil
}

// ValidateMCP checks each catalog selection's shape; which tools a catalog
// actually holds is only known to the host that provides it, at bind time.
func ValidateMCP(catalogs map[string]PromptMCP) error {
	for _, catalog := range sortedKeys(catalogs) {
		selection := catalogs[catalog]
		if selection.MaxResultTokens < 0 {
			return fmt.Errorf("mcp.%s.maxResultTokens must not be negative", catalog)
		}
		if len(selection.Tools) == 0 {
			return fmt.Errorf("mcp.%s: tools must list at least one tool to expose", catalog)
		}
		for _, name := range sortedKeys(selection.Tools) {
			if err := selection.Tools[name].validate(); err != nil {
				return fmt.Errorf("mcp.%s.tools.%s: %w", catalog, name, err)
			}
		}
	}
	return nil
}

func (t PromptMCPTool) validate() error {
	if t.Tool == "" && (len(t.Set) > 0 || t.Description != "") {
		return fmt.Errorf("an alias needs tool, the catalog tool it exposes")
	}
	if t.Permission == "" && t.policyOnly() {
		return fmt.Errorf("a policy (allow|ask|deny) or an alias object is required")
	}
	switch t.Permission {
	case "", ToolPolicyAllow, ToolPolicyAsk, ToolPolicyDeny:
		return nil
	}
	return fmt.Errorf("invalid permission %q; want allow, ask or deny", t.Permission)
}

// JSONSchema declares both encodings of an entry; reflection would only see
// the object half.
func (PromptMCPTool) JSONSchema() *jsonschema.Schema {
	policy := &jsonschema.Schema{Type: "string", Enum: []any{"allow", "ask", "deny"}}
	properties := jsonschema.NewProperties()
	properties.Set("tool", &jsonschema.Schema{Type: "string", Description: "The catalog tool this entry exposes under its own name."})
	properties.Set("set", &jsonschema.Schema{Type: "object", Description: "Arguments pinned on every call and hidden from the input schema."})
	properties.Set("permission", policy)
	properties.Set("description", &jsonschema.Schema{Type: "string", Description: "Description the agent sees in place of the catalog's."})
	return &jsonschema.Schema{
		Description: "A policy for the catalog tool of the same name, or an alias of a catalog tool.",
		OneOf: []*jsonschema.Schema{policy, {
			Type: "object", Properties: properties, AdditionalProperties: jsonschema.FalseSchema,
		}},
	}
}
