package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
)

// ModelDef is the in-memory shape used by the configure wizard and `captain
// ai models`. It carries just enough metadata to render a picker row; pricing
// and context data live in pkg/ai/pricing (sourced from OpenRouter) and are
// looked up by id at render time.
type ModelDef struct {
	ID   string `json:"id"`
	Name string `json:"label,omitempty"`
	// Provider names the family that owns the model id; Mode names the mechanism
	// it runs on. Together they are the runtime — there is no composite id.
	Provider          string          `json:"provider,omitempty"`
	Mode              api.RuntimeMode `json:"mode,omitempty"`
	ReleaseDate       string          `json:"releaseDate,omitempty"`
	CapabilitiesKnown bool            `json:"capabilitiesKnown,omitempty"`
	Reasoning         bool            `json:"reasoning,omitempty"`
	Temperature       bool            `json:"temperature"`
	InputMediaTypes   []string        `json:"inputMediaTypes,omitempty"`
	SupportedEfforts  []api.Effort    `json:"supportedEfforts,omitempty"`
	DefaultEffort     api.Effort      `json:"defaultEffort,omitempty"`
	Priority          int             `json:"priority,omitempty"`

	// Disabled marks a model the user has taken out of circulation. It is set by
	// ApplyDisabled on the whoami probe only — the page must still render the row
	// so the toggle has something to switch back on. Every other consumer drops
	// disabled models rather than annotating them.
	Disabled bool `json:"disabled,omitempty"`
}

// ModelProvider resolves the provider descriptor behind Provider, or nil when
// the row carries no provider (a raw listing that was never attributed).
func (m ModelDef) ModelProvider() *api.ModelProvider {
	p, _ := api.ProviderByName(m.Provider)
	return p
}

// remoteModelsTimeout caps each /v1/models call. The configure wizard is an
// interactive form; if the listing cannot complete within this budget the
// caller surfaces an error to the user instead of blocking the form.
const remoteModelsTimeout = 5 * time.Second

var defaultModelListEndpoints = map[string]string{
	Anthropic.Name: "https://api.anthropic.com/v1/models",
	OpenAI.Name:    "https://api.openai.com/v1/models",
	Google.Name:    "https://generativelanguage.googleapis.com/v1beta/models",
	DeepSeek.Name:  "https://api.deepseek.com/models",
	SubQ.Name:      "https://api.subq.ai/v1/models",
	Jev.Name:       "https://api.typesafe.ai/v1/models",
}

// modelsListResponse covers the wire shape used by provider model-list APIs.
type modelsListResponse struct {
	Data   []modelEntry `json:"data"`
	Models []modelEntry `json:"models"`
	// Anthropic pages with has_more/last_id, Google with nextPageToken. The
	// others return the whole list at once.
	HasMore       bool   `json:"has_more"`
	LastID        string `json:"last_id"`
	NextPageToken string `json:"nextPageToken"`
}

// modelsPageSize is the most either paging provider returns at once.
const modelsPageSize = "1000"

// modelsPageURL adds p's paging parameters to endpoint. after is the marker of
// the previous page, empty for the first.
func modelsPageURL(p *ModelProvider, endpoint, after string) (string, error) {
	size, marker := "", ""
	switch p {
	case Anthropic:
		size, marker = "limit", "after_id"
	case Google:
		size, marker = "pageSize", "pageToken"
	default:
		return endpoint, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid model-list endpoint for %s", p.Name)
	}
	query := u.Query()
	query.Set(size, modelsPageSize)
	if after != "" {
		query.Set(marker, after)
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// nextPage is the marker of the page after this one, empty when it is the last.
func (r modelsListResponse) nextPage(p *ModelProvider) (string, error) {
	switch p {
	case Anthropic:
		if r.HasMore && r.LastID == "" {
			return "", fmt.Errorf("%s models: more pages were announced without a last_id to continue from", p.Name)
		}
		if r.HasMore {
			return r.LastID, nil
		}
	case Google:
		return r.NextPageToken, nil
	}
	return "", nil
}

type modelEntry struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	Name        string `json:"name"` // gemini surfaces "models/<id>" here
	Created     int64  `json:"created"`
	CreatedAt   string `json:"created_at"`
	ReleaseDate string `json:"release_date"`
}

type ModelHTTPError struct {
	Provider   string
	StatusCode int
}

func (e ModelHTTPError) Error() string {
	return fmt.Sprintf("%s models: HTTP %d", e.Provider, e.StatusCode)
}

// ModelTransportError keeps custom endpoint details out of user-visible errors
// while preserving the underlying cause for errors.Is/errors.As callers.
type ModelTransportError struct {
	Provider string
	Err      error
}

func (e ModelTransportError) Error() string {
	return fmt.Sprintf("%s models: transport request failed", e.Provider)
}

func (e ModelTransportError) Unwrap() error { return e.Err }

// FetchOpenAIModels calls https://api.openai.com/v1/models and returns the
// available model IDs as ModelDefs scoped to BackendOpenAI. apiKey is sent
// as a Bearer token. An empty apiKey returns an error without making a
// request.
func FetchOpenAIModels(ctx context.Context, apiKey string) ([]ModelDef, error) {
	return fetchModelsAtEndpoint(ctx, OpenAI, apiKey, defaultModelListEndpoints[OpenAI.Name])
}

// FetchAnthropicModels calls https://api.anthropic.com/v1/models and returns
// the available model IDs as ModelDefs scoped to BackendAnthropic. apiKey is
// sent via the x-api-key header along with the required anthropic-version
// header. An empty apiKey returns an error without making a request.
func FetchAnthropicModels(ctx context.Context, apiKey string) ([]ModelDef, error) {
	return fetchModelsAtEndpoint(ctx, Anthropic, apiKey, defaultModelListEndpoints[Anthropic.Name])
}

// FetchGeminiModels calls Google's Generative Language ListModels endpoint
// and returns the IDs scoped to BackendGemini. The endpoint authenticates via
// the x-goog-api-key header. The returned `name` field is shaped
// "models/gemini-2.5-flash"; we strip the prefix so callers see the bare id.
func FetchGeminiModels(ctx context.Context, apiKey string) ([]ModelDef, error) {
	return fetchModelsAtEndpoint(ctx, Google, apiKey, defaultModelListEndpoints[Google.Name])
}

// FetchDeepSeekModels calls https://api.deepseek.com/models and returns the
// available model IDs as ModelDefs scoped to BackendDeepSeek. DeepSeek's API is
// OpenAI-compatible, so the endpoint is a Bearer-authenticated, OpenAI-shaped
// listing. An empty apiKey returns an error without making a request.
func FetchDeepSeekModels(ctx context.Context, apiKey string) ([]ModelDef, error) {
	return fetchModelsAtEndpoint(ctx, DeepSeek, apiKey, defaultModelListEndpoints[DeepSeek.Name])
}

// FetchJevModels lists TypeSafe models available to the authenticated account.
func FetchJevModels(ctx context.Context, apiKey string) ([]ModelDef, error) {
	return fetchModelsAtEndpoint(ctx, Jev, apiKey, defaultModelListEndpoints[Jev.Name])
}

// modelListEndpoint resolves a provider base URL to the exact URL used by the
// model-list request. APIURL follows Config.APIURL's base-URL convention; a URL
// already ending in /models is also accepted. Gemini deliberately retains its
// existing no-custom-endpoint contract.
func modelListEndpoint(p *ModelProvider, apiURL string) (string, error) {
	apiURL = strings.TrimSpace(apiURL)
	if apiURL == "" {
		endpoint, ok := defaultModelListEndpoints[p.Name]
		if !ok {
			return "", fmt.Errorf("provider %s has no live model listing", p.Name)
		}
		return endpoint, nil
	}
	if p == Google {
		return "", fmt.Errorf("provider %s does not support a custom model-list endpoint", p.Name)
	}
	u, err := url.Parse(apiURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid model-list endpoint for %s", p.Name)
	}
	u.Fragment = ""
	path := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(path, "/models") {
		switch p {
		case Anthropic, Jev, SubQ:
			if strings.HasSuffix(path, "/v1") {
				path += "/models"
			} else {
				path += "/v1/models"
			}
		case OpenAI, DeepSeek:
			path += "/models"
		default:
			return "", fmt.Errorf("provider %s has no live model listing", p.Name)
		}
	}
	u.Path = path
	return u.String(), nil
}

func modelAPIURLEnvVars(p *ModelProvider) []string {
	switch p {
	case Anthropic:
		return []string{"ANTHROPIC_BASE_URL"}
	case OpenAI:
		return []string{"OPENAI_BASE_URL"}
	case DeepSeek:
		return []string{"DEEPSEEK_BASE_URL"}
	case Jev:
		return []string{"TYPESAFE_BASE_URL"}
	default:
		return nil
	}
}

func fetchModelsAtEndpoint(ctx context.Context, p *ModelProvider, apiKey, endpoint string) ([]ModelDef, error) {
	if strings.TrimSpace(apiKey) == "" {
		envVars := AuthEnvVars(p, p.VaultMode())
		if len(envVars) == 0 {
			return nil, fmt.Errorf("provider %s has no live model listing", p.Name)
		}
		return nil, fmt.Errorf("%s is not set", envVars[0])
	}
	var entries []modelEntry
	seen := map[string]bool{}
	for after := ""; ; {
		page, err := fetchModelsPage(ctx, p, apiKey, endpoint, after)
		if err != nil {
			return nil, err
		}
		if len(page.Data) > 0 {
			entries = append(entries, page.Data...)
		} else {
			entries = append(entries, page.Models...)
		}
		if after, err = page.nextPage(p); err != nil {
			return nil, err
		}
		if after == "" {
			return modelDefsFromEntries(p, entries)
		}
		if seen[after] {
			return nil, fmt.Errorf("%s models: the listing repeats page %q", p.Name, after)
		}
		seen[after] = true
	}
}

func fetchModelsPage(ctx context.Context, p *ModelProvider, apiKey, endpoint, after string) (modelsListResponse, error) {
	pageURL, err := modelsPageURL(p, endpoint, after)
	if err != nil {
		return modelsListResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return modelsListResponse{}, fmt.Errorf("build %s models request: %w", p.Name, err)
	}
	switch p {
	case Anthropic:
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	case Google:
		req.Header.Set("x-goog-api-key", apiKey)
	case OpenAI, DeepSeek, Jev, SubQ:
		req.Header.Set("Authorization", "Bearer "+apiKey)
	default:
		return modelsListResponse{}, fmt.Errorf("provider %s has no live model listing", p.Name)
	}
	return doModelsRequest(req, p)
}

// doModelsRequest issues req with the default client and decodes the
// permissive listing shape. Centralising this keeps the provider fetchers
// behaviourally identical (same timeouts, same error messages).
func doModelsRequest(req *http.Request, p *ModelProvider) (modelsListResponse, error) {
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		// url.Error includes the full request URL, which may carry tenant or
		// credential-bearing query data on custom endpoints. Preserve the cause
		// for programmatic inspection but never render it to the user.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return modelsListResponse{}, ModelTransportError{Provider: p.Name, Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return modelsListResponse{}, ModelHTTPError{Provider: p.Name, StatusCode: resp.StatusCode}
	}

	var body modelsListResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return modelsListResponse{}, fmt.Errorf("%s models decode: %w", p.Name, err)
	}
	return body, nil
}

// modelDefsFromEntries projects each listed entry into a ModelDef tagged with
// the provider that owns it.
func modelDefsFromEntries(p *ModelProvider, entries []modelEntry) ([]ModelDef, error) {
	out := make([]ModelDef, 0, len(entries))
	for _, m := range entries {
		id := m.ID
		if id == "" {
			id = strings.TrimPrefix(m.Name, "models/")
		}
		if id == "" || (p == SubQ && !strings.HasPrefix(id, "subq-savant-")) {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = id
		}
		releaseDate := m.releaseDate()
		if releaseDate == "" {
			releaseDate = CatalogReleaseDate(p, p.VaultMode(), id)
		}
		def := ModelDef{ID: id, Name: name, Provider: p.Name, Mode: p.VaultMode(), ReleaseDate: releaseDate}
		if registry, ok := RegistryModelDef(p, p.VaultMode(), id); ok {
			def.CapabilitiesKnown = registry.CapabilitiesKnown
			def.Reasoning = registry.Reasoning
			def.Temperature = registry.Temperature
			def.SupportedEfforts = registry.SupportedEfforts
			def.DefaultEffort = registry.DefaultEffort
			def.Priority = registry.Priority
		}
		out = append(out, def)
	}
	if p == SubQ && len(out) == 0 {
		return nil, fmt.Errorf("SubQ token has no access to Savant models")
	}
	return out, nil
}

func (m modelEntry) releaseDate() string {
	if m.ReleaseDate != "" {
		return normalizeReleaseDate(m.ReleaseDate)
	}
	if m.Created > 0 {
		return time.Unix(m.Created, 0).UTC().Format("2006-01-02")
	}
	return normalizeReleaseDate(m.CreatedAt)
}

// ListModels fetches the provider's live catalogue with its resolved credential.
// SubQ uses this endpoint to validate access while its CLI menu stays curated.
func ListModels(ctx context.Context, p *ModelProvider) ([]ModelDef, error) {
	resolved, err := ResolveAPIKey(p, p.VaultMode())
	if err != nil {
		return nil, err
	}
	return ListModelsWithAPIKey(ctx, p, resolved.Token)
}

// ListModelsWithAPIKey validates a candidate credential directly against the
// provider model endpoint without reading or writing Captain's credential vault.
func ListModelsWithAPIKey(ctx context.Context, p *ModelProvider, apiKey string) ([]ModelDef, error) {
	return ListModelsWithAPIKeyAndURL(ctx, p, apiKey, "")
}

// ListModelsWithAPIKeyAndURL is ListModelsWithAPIKey with an optional provider
// base-URL override. The exact resolved request URL is shared with the persisted
// model-cache identity so endpoint-specific availability cannot cross caches.
func ListModelsWithAPIKeyAndURL(ctx context.Context, p *ModelProvider, apiKey, apiURL string) ([]ModelDef, error) {
	endpoint, err := modelListEndpoint(p, apiURL)
	if err != nil {
		return nil, err
	}
	return listModelsWithAPIKeyAtEndpoint(ctx, p, apiKey, endpoint)
}

func listModelsWithAPIKeyAtEndpoint(ctx context.Context, p *ModelProvider, apiKey, endpoint string) ([]ModelDef, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, remoteModelsTimeout)
	defer cancel()

	models, err := fetchModelsAtEndpoint(fetchCtx, p, apiKey, endpoint)
	if err != nil {
		return nil, err
	}

	sort.SliceStable(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}
