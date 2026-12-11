package cli

import (
	"context"

	"github.com/flanksource/captain/pkg/api"
)

// requestCatalog is a host tool catalog as the request that rendered a prompt
// provides it. A run outlives that request and executes under a task context
// of its own, so the catalog is listed with the run's lifetime but the
// request's values (identity, tenant, the UI session), which its handlers keep.
type requestCatalog struct {
	provider api.ToolProvider
	request  context.Context
}

func (c requestCatalog) ToolSet(ctx context.Context) (api.ToolSet, error) {
	return c.provider.ToolSet(requestValues{Context: ctx, request: c.request})
}

// requestValues takes its lifetime from the run and its values from the run
// first, then from the request that launched it.
type requestValues struct {
	context.Context
	request context.Context
}

func (c requestValues) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.request.Value(key)
}

// hostCatalogs are the tool catalogs ctx's PromptSources provide, each scoped
// to ctx's values; nil when the host provides none.
func hostCatalogs(ctx context.Context) map[string]api.ToolProvider {
	provided := promptSourcesFromContext(ctx).Catalogs
	if len(provided) == 0 {
		return nil
	}
	request := context.WithoutCancel(ctx)
	out := make(map[string]api.ToolProvider, len(provided))
	for name, provider := range provided {
		out[name] = requestCatalog{provider: provider, request: request}
	}
	return out
}

// withHostCatalogs makes every render through render carry the catalogs of the
// context it renders under, fan-out items included.
func withHostCatalogs(render renderPromptData) renderPromptData {
	return func(ctx context.Context, data map[string]any, deferHooks bool) (PromptRenderResult, error) {
		rendered, err := render(ctx, data, deferHooks)
		rendered.catalogs = hostCatalogs(ctx)
		return rendered, err
	}
}
