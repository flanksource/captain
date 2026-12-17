package genkit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"

	anthropicoption "github.com/anthropics/anthropic-sdk-go/option"
	"github.com/firebase/genkit/go/core/api"
	gk "github.com/firebase/genkit/go/genkit"
	"github.com/firebase/genkit/go/plugins/anthropic"
	"github.com/firebase/genkit/go/plugins/compat_oai"
	"github.com/firebase/genkit/go/plugins/compat_oai/openai"
	"github.com/firebase/genkit/go/plugins/googlegenai"
	"github.com/openai/openai-go/option"
)

// deepSeekBaseURL is DeepSeek's OpenAI-compatible endpoint. The compat_oai
// client appends /chat/completions, which DeepSeek serves at this base.
const deepSeekBaseURL = "https://api.deepseek.com"

// instanceKey identifies a cached genkit instance. genkit.Init is heavy and
// registers a key-scoped plugin, so one instance is reused per
// (provider, apiKey, baseURL, requestTimeout). genkit serves the API mode only,
// so the mode adds nothing to the key.
//
// baseURL is part of the key, not just the plugin: an instance built against one
// endpoint would otherwise be served from the cache to a caller that asked for a
// different one, making the override silently order-dependent. requestTimeout
// is in the key for the same reason: the plugin's client carries it.
type instanceKey struct {
	provider       string
	apiKey         string
	baseURL        string
	requestTimeout time.Duration
}

// instanceEntry guards a single genkit.Init with a sync.Once so concurrent
// callers for the same key share one instance instead of racing heavy inits.
type instanceEntry struct {
	once sync.Once
	g    *gk.Genkit
	err  error
}

var instances sync.Map // instanceKey -> *instanceEntry

// getInstance returns the cached *gk.Genkit for (provider, apiKey, baseURL,
// requestTimeout), initializing it on first use. An empty baseURL means the
// provider's default endpoint, and a zero requestTimeout the SDK's own. A
// missing API key is a loud error.
func getInstance(ctx context.Context, provider *ai.ModelProvider, apiKey, baseURL string, requestTimeout time.Duration) (*gk.Genkit, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("%w: genkit provider is missing an API key for %q", ai.ErrNoAPIKey, provider.Name)
	}

	v, _ := instances.LoadOrStore(instanceKey{provider: provider.Name, apiKey: apiKey, baseURL: baseURL, requestTimeout: requestTimeout}, &instanceEntry{})
	entry := v.(*instanceEntry)
	entry.once.Do(func() {
		plugin, err := pluginFor(provider, apiKey, baseURL, requestTimeout)
		if err != nil {
			entry.err = err
			return
		}
		entry.g = gk.Init(ctx, gk.WithPlugins(plugin))
	})
	return entry.g, entry.err
}

// pluginFor builds the single genkit plugin for one provider's API mode, pointed
// at baseURL when the caller overrode it, and sending its requests with
// ai.RequestTimeoutClient when requestTimeout is set.
func pluginFor(provider *ai.ModelProvider, apiKey, baseURL string, requestTimeout time.Duration) (api.Plugin, error) {
	var openAIOpts []option.RequestOption
	if requestTimeout > 0 {
		openAIOpts = append(openAIOpts, option.WithHTTPClient(ai.RequestTimeoutClient(requestTimeout)))
	}
	switch provider {
	case ai.Anthropic:
		plugin := &anthropic.Anthropic{APIKey: apiKey, BaseURL: baseURL, Models: anthropicModels()}
		if requestTimeout > 0 {
			plugin.Opts = append(plugin.Opts, anthropicoption.WithHTTPClient(ai.RequestTimeoutClient(requestTimeout)))
		}
		return plugin, nil
	case ai.OpenAI:
		plugin := &openai.OpenAI{APIKey: apiKey, Opts: openAIOpts}
		if baseURL != "" {
			// openai.OpenAI has no BaseURL field; the endpoint is a client option.
			plugin.Opts = append(plugin.Opts, option.WithBaseURL(baseURL))
		}
		return plugin, nil
	case ai.Google:
		if baseURL != "" {
			// googlegenai exposes no endpoint override, so honouring the request
			// is impossible. Failing beats silently calling the real API with
			// what the caller believes is a redirected client.
			return nil, fmt.Errorf("genkit provider: %q does not support an API URL override (requested %q)", provider.Name, baseURL)
		}
		plugin := &googlegenai.GoogleAI{APIKey: apiKey}
		if requestTimeout > 0 {
			plugin.HTTPClient = ai.RequestTimeoutClient(requestTimeout)
		}
		return plugin, nil
	case ai.DeepSeek:
		// DeepSeek is OpenAI-compatible; the compat_oai plugin resolves models
		// dynamically under the "deepseek/" provider namespace.
		endpoint := baseURL
		if endpoint == "" {
			endpoint = deepSeekBaseURL
		}
		return &compat_oai.OpenAICompatible{Provider: "deepseek", APIKey: apiKey, BaseURL: endpoint, Opts: openAIOpts}, nil
	default:
		return nil, fmt.Errorf("genkit provider: unsupported provider %q (supported: %s)", provider.Name, ai.ProviderList())
	}
}
