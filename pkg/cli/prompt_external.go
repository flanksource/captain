package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/clicky/mcp"
)

type externalCatalog struct {
	name     string
	provider *aichat.MCPToolProvider
}

func (c externalCatalog) ToolSet(ctx context.Context) (api.ToolSet, error) {
	set, err := c.provider.ToolSet(ctx)
	if err != nil {
		return api.ToolSet{}, err
	}
	if err := nativeCatalogNames(c.name, set); err != nil {
		return api.ToolSet{}, err
	}
	return set, nil
}

func nativeCatalogNames(name string, set api.ToolSet) error {
	normalize := func(s string) string { return strings.ReplaceAll(strings.TrimPrefix(s, name+"_"), " ", "_") }
	seen := map[string]bool{}
	for i := range set.Definitions {
		key := normalize(set.Definitions[i].Name)
		if seen[key] {
			return fmt.Errorf("MCP catalog %s has duplicate tool %q", name, key)
		}
		seen[key] = true
		set.Definitions[i].Name = key
	}
	for i := range set.Catalog {
		set.Catalog[i].Name = normalize(set.Catalog[i].Name)
	}
	return nil
}

func runExternalCatalog(ctx context.Context, name string, inv PromptInvocation) (result PromptRunResult, err error) {
	cfg, ok, err := mcp.NewServerRegistry("captain").Get(name)
	if err != nil {
		return result, err
	}
	if !ok || cfg.Command == "" {
		return result, fmt.Errorf("--mcp-catalog %q requires a registered stdio server", name)
	}
	if err := cfg.Validate(); err != nil {
		return result, fmt.Errorf("--mcp-catalog %q: %w", name, err)
	}
	server := aichat.MCPServer{
		Name: name, Command: cfg.Command, Args: cfg.Args,
		IncludeTools: cfg.IncludeTools, ExcludeTools: cfg.ExcludeTools,
		DiscoveryTimeout: time.Minute, // Clicky's default client timeout.
	}
	if cfg.Timeout != "" {
		server.DiscoveryTimeout, err = time.ParseDuration(cfg.Timeout)
		if err != nil {
			return result, fmt.Errorf("--mcp-catalog %q timeout: %w", name, err)
		}
	}
	for k, v := range cfg.Env {
		server.Env = append(server.Env, k+"="+v)
	}
	p := aichat.NewMCPToolProvider(aichat.MCPToolProviderOptions{Servers: []aichat.MCPServer{server}})
	defer func() { err = errors.Join(err, p.Close()) }()
	// The stdio process must outlive the runner task that lists its tools.
	if _, err := p.ToolSet(ctx); err != nil {
		return result, err
	}
	sources := promptSourcesFromContext(ctx)
	if sources.Catalogs[name] != nil {
		return result, fmt.Errorf("catalog %q already bound", name)
	}
	sources.Catalogs = maps.Clone(sources.Catalogs)
	if sources.Catalogs == nil {
		sources.Catalogs = map[string]aichat.ToolProvider{}
	}
	sources.Catalogs[name] = externalCatalog{name, p}
	return RunPrompt(ContextWithPromptSources(ctx, sources), inv)
}
