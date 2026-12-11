package promptrun

import (
	"context"
	"fmt"
	"maps"
	"slices"

	aitools "github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
)

// catalogPermissions is the permission model a host built its catalog with
// (clicky's CobraToolProvider returns it rather than applying it), so a prompt
// exposing the catalog's tools starts from the same answers the host's own
// session gets.
type catalogPermissions interface {
	ToolPolicy() api.PermissionPolicy
	Strategies() []api.PermissionStrategy
}

type boundCatalogTool struct {
	catalog    string
	definition api.ToolDefinition
}

// bindMCPTools exposes the tools spec.MCP selects from the host's in-process
// catalogs as caller tools on Config.Tools, after the host's own and the inline
// ones, so admission, approval and every provider (the CLI agents through the
// callertools endpoint) see them like any other caller tool. Each catalog is
// listed under ctx, the run's, so its handlers keep that context's values. A
// catalog the host does not provide fails the run: nothing is spawned in its
// place.
func bindMCPTools(ctx context.Context, in *Input) error {
	declared := in.Resolved.Spec.MCP
	if len(declared) == 0 {
		return nil
	}
	if in.Provider != nil {
		return fmt.Errorf("promptrun: the spec selects mcp catalog tools, but a supplied Provider owns its own tool wiring and would never expose them")
	}
	var bound []boundCatalogTool
	for _, catalog := range slices.Sorted(maps.Keys(declared)) {
		provider, ok := in.Catalogs[catalog]
		if !ok || provider == nil {
			return fmt.Errorf("promptrun: mcp catalog %q is not provided by this host", catalog)
		}
		set, err := provider.ToolSet(ctx)
		if err != nil {
			return fmt.Errorf("promptrun: mcp catalog %q: %w", catalog, err)
		}
		definitions, err := selectCatalogTools(catalog, declared[catalog], set, provider)
		if err != nil {
			return err
		}
		for _, definition := range definitions {
			bound = append(bound, boundCatalogTool{catalog: catalog, definition: definition})
		}
	}
	definitions, err := namespaceCollisions(in.Config.Tools, bound)
	if err != nil {
		return err
	}
	in.Config.Tools = append(append([]api.ToolDefinition(nil), in.Config.Tools...), definitions...)
	return nil
}

// selectCatalogTools keeps the allowlisted tools of one catalog, each under the
// name it is exposed as, with its pinned arguments and its permission: the
// entry's own, else the catalog's answer for the tool it exposes. A denied
// entry is not exposed at all.
func selectCatalogTools(catalog string, selection api.PromptMCP, set api.ToolSet, provider api.ToolProvider) ([]api.ToolDefinition, error) {
	held := map[string]api.ToolDefinition{}
	for _, definition := range set.Definitions {
		held[definition.Name] = definition
	}
	names := slices.Sorted(maps.Keys(selection.Tools))
	sources := map[string]api.ToolDefinition{}
	for _, name := range names {
		source := sourceTool(name, selection.Tools[name])
		definition, ok := held[source]
		if !ok {
			return nil, fmt.Errorf("promptrun: mcp.%s.tools.%s: catalog %q has no tool %q", catalog, name, catalog, source)
		}
		sources[source] = definition
	}
	policies, err := aitools.ResolveToolPermissions(slices.Collect(maps.Values(sources)), catalogResolveOptions(provider))
	if err != nil {
		return nil, fmt.Errorf("promptrun: mcp catalog %q: %w", catalog, err)
	}
	var out []api.ToolDefinition
	for _, name := range names {
		entry := selection.Tools[name]
		source := sourceTool(name, entry)
		permission := entry.Permission
		if permission == "" {
			permission = policies[source]
		}
		if permission == api.ToolPolicyDeny {
			continue
		}
		pinned := maps.Clone(selection.Set)
		if pinned == nil {
			pinned = map[string]any{}
		}
		maps.Copy(pinned, entry.Set)
		definition, err := pinArguments(sources[source], pinned)
		if err != nil {
			return nil, fmt.Errorf("promptrun: mcp.%s.tools.%s: %w", catalog, name, err)
		}
		definition.Name, definition.DefaultPermission = name, permission
		if entry.Description != "" {
			definition.Description = entry.Description
		}
		out = append(out, definition)
	}
	return out, nil
}

func sourceTool(name string, entry api.PromptMCPTool) string {
	if entry.Tool != "" {
		return entry.Tool
	}
	return name
}

func catalogResolveOptions(provider api.ToolProvider) aitools.ResolveOptions {
	permissions, ok := provider.(catalogPermissions)
	if !ok {
		return aitools.ResolveOptions{}
	}
	return aitools.ResolveOptions{Policy: permissions.ToolPolicy(), Strategies: permissions.Strategies()}
}

// pinArguments removes the pinned keys from the tool's input schema and forces
// them onto every call, so the agent can neither see nor override them. A key
// the tool does not take is refused rather than passed through to fail later.
func pinArguments(definition api.ToolDefinition, pinned map[string]any) (api.ToolDefinition, error) {
	if len(pinned) == 0 {
		return definition, nil
	}
	properties, _ := definition.InputSchema["properties"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(pinned)) {
		if _, ok := properties[key]; !ok {
			return api.ToolDefinition{}, fmt.Errorf("set key %q is not an input of catalog tool %q", key, definition.Name)
		}
	}
	schema := maps.Clone(definition.InputSchema)
	properties = maps.Clone(properties)
	for key := range pinned {
		delete(properties, key)
	}
	schema["properties"] = properties
	if required, ok := schema["required"]; ok {
		kept, err := withoutPinned(required, pinned)
		if err != nil {
			return api.ToolDefinition{}, fmt.Errorf("catalog tool %q: %w", definition.Name, err)
		}
		schema["required"] = kept
	}
	handler := definition.Handler
	definition.InputSchema = schema
	definition.Handler = func(ctx context.Context, input map[string]any) (any, error) {
		args := maps.Clone(input)
		if args == nil {
			args = map[string]any{}
		}
		maps.Copy(args, pinned)
		return handler(ctx, args)
	}
	return definition, nil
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

// namespaceCollisions names each bound tool <catalog>_<tool> only where its
// exposed name collides with a tool the host or another catalog supplies; a
// collision that survives the namespace is refused.
func namespaceCollisions(existing []api.ToolDefinition, bound []boundCatalogTool) ([]api.ToolDefinition, error) {
	counts := map[string]int{}
	for _, definition := range existing {
		counts[definition.Name]++
	}
	for _, tool := range bound {
		counts[tool.definition.Name]++
	}
	taken := map[string]bool{}
	for _, definition := range existing {
		taken[definition.Name] = true
	}
	out := make([]api.ToolDefinition, 0, len(bound))
	for _, tool := range bound {
		definition := tool.definition
		if counts[definition.Name] > 1 {
			definition.Name = tool.catalog + "_" + definition.Name
		}
		if taken[definition.Name] {
			return nil, fmt.Errorf("promptrun: mcp catalog %q tool %q collides with another tool even as %q", tool.catalog, tool.definition.Name, definition.Name)
		}
		taken[definition.Name] = true
		out = append(out, definition)
	}
	return out, nil
}
