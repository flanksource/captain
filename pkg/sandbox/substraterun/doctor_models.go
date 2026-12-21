package substraterun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
)

type modelProbe struct {
	version              string
	name, token, account string
	oauth                bool
	transport            http.RoundTripper
	defaults             captainconfig.AIDefaults
}

var modelLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,149}$`)
var codexVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
var errUnauthorized = errors.New("HTTP 401 · credential rejected")

// The CLI's default transport logs error bodies. Keep authenticated diagnostics private.
var metadataTransport = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, IdleConnTimeout: 30 * time.Second}

// Metadata requests never follow redirects, refresh credentials or relay provider response bodies.
func (p modelProbe) get(ctx context.Context, endpoint string, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if p.name == "Claude" {
		req.Header.Set("anthropic-version", "2023-06-01")
		if p.oauth {
			req.Header.Set("anthropic-beta", "oauth-2025-04-20")
		} else {
			req.Header.Set("x-api-key", p.token)
		}
	}
	if p.name != "Claude" || p.oauth {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	if p.account != "" {
		req.Header.Set("ChatGPT-Account-ID", p.account)
	}
	if p.transport == nil {
		p.transport = metadataTransport
	}
	client := http.Client{Timeout: 8 * time.Second, Transport: p.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("provider timed out")
		}
		return errors.New("provider connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return errUnauthorized
		}
		if resp.StatusCode == http.StatusForbidden && req.URL.Path == "/api/oauth/usage" {
			var denied struct {
				Error struct {
					Details struct {
						Scopes []string `json:"required_scopes"`
					}
				}
			}
			if err := json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&denied); err == nil && slices.Contains(denied.Error.Details.Scopes, "user:profile") {
				return errors.New("HTTP 403 · Claude token lacks user:profile scope")
			}
		}
		return fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(result); err != nil {
		return errors.New("invalid provider metadata")
	}
	return nil
}

func (p modelProbe) inspect(ctx context.Context) []Check {
	models, err := p.models(ctx)
	var rows []Check
	if errors.Is(err, errUnauthorized) {
		return []Check{{Check: p.name + " token", Status: "failed", Detail: err.Error()}}
	} else if err != nil {
		rows = append(rows, Check{Check: p.name + " models", Status: "unavailable", Detail: err.Error()})
	} else {
		if p.name == "Codex" {
			rows = append(rows, Check{Check: "Codex catalog", Status: "info", Detail: "Local CLI " + p.version + " · runner version not checked"})
		}
		rows = append(rows, p.modelRows(models)...)
	}
	switch {
	case p.name == "Codex":
		return append(rows, p.codexUsage(ctx)...)
	case p.name == "Claude" && p.oauth:
		return append(rows, p.claudeUsage(ctx)...)
	default:
		return append(rows, Check{Check: p.name + " usage", Status: "unavailable", Detail: "API key · subscription limits do not apply"})
	}
}

func (p *modelProbe) models(ctx context.Context) ([]string, error) {
	endpoint := "https://api.openai.com/v1/models"
	if p.name == "Codex" {
		if p.version == "" {
			out, err := exec.CommandContext(ctx, "codex", "--version").Output()
			if err != nil {
				return nil, errors.New("cannot determine local Codex version")
			}
			p.version = strings.TrimPrefix(strings.TrimSpace(string(out)), "codex-cli ")
		}
		if !codexVersion.MatchString(p.version) {
			return nil, errors.New("unexpected Codex version")
		}
		endpoint = "https://chatgpt.com/backend-api/codex/models?client_version=" + p.version
	}
	if p.name == "Claude" {
		endpoint = "https://api.anthropic.com/v1/models?limit=1000"
	}
	var catalog struct {
		Data    []struct{ ID string }
		Models  []struct{ Slug, Visibility string }
		HasMore bool `json:"has_more"`
	}
	if err := p.get(ctx, endpoint, &catalog); err != nil {
		return nil, err
	}
	if catalog.HasMore {
		return nil, errors.New("incomplete provider catalog")
	}
	var models []string
	for _, m := range catalog.Models {
		if m.Visibility == "list" && modelLabel.MatchString(m.Slug) {
			models = append(models, m.Slug)
		}
	}
	for _, m := range catalog.Data {
		if modelLabel.MatchString(m.ID) {
			models = append(models, m.ID)
		}
	}
	if len(models) == 0 {
		return nil, errors.New("no visible models reported")
	}
	slices.Sort(models)
	return slices.Compact(models), nil
}

func (p modelProbe) modelRows(models []string) []Check {
	provider, mode := api.OpenAI, api.ModeAgent
	if p.name == "Claude" {
		provider = api.Anthropic
	}
	if p.name != "Codex" && !p.oauth {
		mode = api.ModeAPI
	}
	disabled := p.defaults.Disabled.Set()
	var enabled, excluded []string
	for _, model := range models {
		if disabled.Model(provider, mode, model) {
			excluded = append(excluded, model)
		} else {
			enabled = append(enabled, model)
		}
	}
	var rows []Check
	if id := p.defaults.Providers[provider.Name].Model; id != "" {
		row := Check{Check: p.name + " default", Status: "ok", Detail: id}
		if !slices.Contains(models, id) {
			row.Status, row.Detail = "warning", id+" · absent from provider catalog"
		} else if slices.Contains(excluded, id) {
			row.Status, row.Detail = "warning", id+" · disabled locally"
		}
		rows = append(rows, row)
	}
	if len(enabled) > 0 {
		rows = append(rows, Check{Check: p.name + " models", Status: "ok", Models: enabled, Detail: strings.Join(enabled, ", ")})
	}
	if len(excluded) > 0 {
		rows = append(rows, Check{Check: p.name + " disabled locally", Status: "info", Models: excluded, Detail: strings.Join(excluded, ", ")})
	}
	return rows
}
