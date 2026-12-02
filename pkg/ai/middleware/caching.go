package middleware

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/cache"
)

type cachingProvider struct {
	provider ai.Provider
	cache    *cache.Cache
}

func (c *cachingProvider) GetModel() string       { return c.provider.GetModel() }
func (c *cachingProvider) GetRuntime() ai.Runtime { return c.provider.GetRuntime() }
func (c *cachingProvider) Unwrap() ai.Provider    { return c.provider }

func (c *cachingProvider) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	streamer, ok := c.provider.(ai.StreamingProvider)
	if !ok {
		return nil, fmt.Errorf("provider %s/%s does not support streaming", c.provider.GetRuntime(), c.provider.GetModel())
	}
	return streamer.ExecuteStream(ctx, req)
}

func (c *cachingProvider) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	if ShouldBypassCache(ctx) {
		return c.provider.Execute(ctx, req)
	}

	cacheIdentity := req.Prompt.CacheIdentity()
	entry, err := c.cache.Get(cacheIdentity, c.provider.GetModel())
	if err == nil && entry != nil && entry.Error == "" {
		log.Debugf("[%s/%s] cache hit", c.provider.GetRuntime(), c.provider.GetModel())
		return &ai.Response{
			Text:     entry.Response,
			Model:    entry.Model,
			Runtime:  c.provider.GetRuntime(),
			CacheHit: true,
			Usage: ai.Usage{
				InputTokens:      entry.TokensInput,
				OutputTokens:     entry.TokensOutput,
				ReasoningTokens:  entry.TokensReasoning,
				CacheReadTokens:  entry.TokensCacheRead,
				CacheWriteTokens: entry.TokensCacheWrite,
			},
		}, nil
	} else if err != nil && !errors.Is(err, cache.ErrNotFound) && !errors.Is(err, cache.ErrCacheDisabled) {
		return nil, err
	}

	log.Debugf("[%s/%s] cache miss", c.provider.GetRuntime(), c.provider.GetModel())

	start := time.Now()
	resp, execErr := c.provider.Execute(ctx, req)
	duration := time.Since(start)

	cacheEntry := &cache.Entry{
		Model:      c.provider.GetModel(),
		Prompt:     cacheIdentity,
		DurationMS: duration.Milliseconds(),
		Provider:   c.provider.GetRuntime().Provider,
	}

	if execErr != nil {
		cacheEntry.Error = execErr.Error()
		_ = c.cache.Set(cacheEntry)
		return resp, execErr
	}

	cacheEntry.Response = resp.Text
	cacheEntry.TokensInput = resp.Usage.InputTokens
	cacheEntry.TokensOutput = resp.Usage.OutputTokens
	cacheEntry.TokensReasoning = resp.Usage.ReasoningTokens
	cacheEntry.TokensCacheRead = resp.Usage.CacheReadTokens
	cacheEntry.TokensCacheWrite = resp.Usage.CacheWriteTokens
	cacheEntry.TokensTotal = resp.Usage.TotalTokens()
	cacheEntry.MaxTokens = req.Budget.MaxTokens
	t, _ := req.Temp()
	cacheEntry.Temperature = t

	_ = c.cache.Set(cacheEntry)
	return resp, nil
}

func WithCache(configs ...cache.Config) Option {
	return func(p ai.Provider) (ai.Provider, error) {
		var cfg cache.Config
		if len(configs) > 0 {
			cfg = configs[0]
		} else {
			cfg = cache.Config{TTL: 7 * 24 * time.Hour}
		}
		c, err := sharedCache(cfg)
		if err != nil {
			return nil, err
		}
		return &cachingProvider{provider: p, cache: c}, nil
	}
}

// sharedCaches holds one open cache per config for the life of the process.
// A provider is built per call and is not closed through its cache, so opening
// a cache per provider leaked a SQLite writer, its readers and a sweeper on
// every build.
var sharedCaches = struct {
	sync.Mutex
	byConfig map[cache.Config]*cache.Cache
}{byConfig: map[cache.Config]*cache.Cache{}}

func sharedCache(cfg cache.Config) (*cache.Cache, error) {
	sharedCaches.Lock()
	defer sharedCaches.Unlock()
	if c, ok := sharedCaches.byConfig[cfg]; ok {
		return c, nil
	}
	c, err := cache.New(cfg)
	if err != nil {
		return nil, err
	}
	sharedCaches.byConfig[cfg] = c
	return c, nil
}

func WithCacheInstance(c *cache.Cache) Option {
	return func(p ai.Provider) (ai.Provider, error) {
		return &cachingProvider{provider: p, cache: c}, nil
	}
}
