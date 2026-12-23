package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/sandbox/substraterun"
	"github.com/flanksource/clicky"
	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
)

var modelURIFlags = []struct{ key, label, provider, auth string }{
	{"anthropic-api-key-uri", "Anthropic API key URI", "anthropic", "api-key"},
	{"anthropic-oauth-token-uri", "Anthropic OAuth URI", "anthropic", "oauth-token"},
	{"openai-api-key-uri", "OpenAI API key URI", "openai", "api-key"},
}

func (opts SubstrateConfigureOptions) applyModels(options map[string]any) error {
	if opts.CodexAuthSecret == "none" {
		delete(options, "codexAuthSecret")
		delete(options, "codexAuthContext")
	} else if opts.CodexAuthSecret != "" {
		cluster, _ := options["codexAuthContext"].(string)
		if opts.KubeContext != "" {
			cluster = opts.KubeContext
		}
		if cluster == "" {
			rules := clientcmd.NewDefaultClientConfigLoadingRules()
			rules.ExplicitPath = opts.Kubeconfig
			cfg, err := rules.Load()
			if err != nil {
				return err
			}
			cluster = cfg.CurrentContext
		}
		options["codexAuthContext"] = cluster
		options["codexAuthSecret"] = opts.CodexAuthSecret
	}
	if opts.ClaudeSetupToken != "" {
		if err := opts.configureClaude(); err != nil {
			return err
		}
	}
	if opts.AnthropicAPIKeyURI != "" && opts.AnthropicOAuthTokenURI != "" {
		return fmt.Errorf("choose one Anthropic credential, API key or OAuth token")
	}
	uris := map[string]string{
		"anthropic-api-key-uri": opts.AnthropicAPIKeyURI, "anthropic-oauth-token-uri": opts.AnthropicOAuthTokenURI,
		"openai-api-key-uri": opts.OpenAIAPIKeyURI,
	}
	for _, field := range modelURIFlags {
		uri := strings.TrimSpace(uris[field.key])
		if uri == "" {
			continue
		}
		if err := substraterun.ValidateCredentialURI(uri); err != nil {
			return fmt.Errorf("--%s: %w", field.key, err)
		}
		entries, ok := options["credentials"].([]any)
		if !ok && options["credentials"] != nil {
			return fmt.Errorf("credentials must be a list")
		}
		entries = slices.DeleteFunc(slices.Clone(entries), func(item any) bool {
			c, ok := item.(map[string]any)
			return ok && c["provider"] == field.provider
		})
		options["credentials"] = append(entries, map[string]any{"provider": field.provider, "auth": field.auth, "uri": uri})
	}
	if opts.TrustBundle != "" {
		options["trustBundle"] = opts.TrustBundle
	} else if options["trustBundle"] == nil && options["template"] == "gavel-runner" && options["credentials"] != nil {
		options["trustBundle"] = substraterun.GavelTrustBundle
	}
	if opts.Egress == "none" {
		delete(options, "egress")
	} else if opts.Egress != "" {
		var hosts []string
		for _, host := range strings.Split(opts.Egress, ",") {
			hosts = append(hosts, strings.TrimSpace(host))
		}
		options["egress"] = hosts
	}
	return substraterun.ValidateModelAccess(options)
}

func updateSubstrateModels(ctx context.Context, opts SubstrateConfigureOptions) error {
	if opts.ClaudeSetupToken == "" && opts.CodexAuthSecret == "" && opts.Egress == "" && opts.TrustBundle == "" && opts.OpenAIAPIKeyURI == "" && opts.AnthropicAPIKeyURI == "" && opts.AnthropicOAuthTokenURI == "" {
		return fmt.Errorf("supply model settings or use --model-only -i")
	}
	if opts.ClaudeSetupToken != "" || (opts.CodexAuthSecret != "" && opts.CodexAuthSecret != "none") {
		config, _, err := captainconfig.Load()
		if err != nil {
			return err
		}
		backend := config.Sandbox.Backends[opts.Backend]
		if backend.Kind != "substrate" || backend.Options == nil {
			return fmt.Errorf("--model-only requires a configured substrate backend, got %q", opts.Backend)
		}
		if err := opts.applyModels(backend.Options); err != nil {
			return err
		}
		if opts.KubeContext == "" {
			opts.KubeContext, _ = backend.Options["codexAuthContext"].(string)
		}
		if err := opts.setupLogins(ctx, backend.Options); err != nil {
			return err
		}
	}
	return captainconfig.Update(func(config *captainconfig.Config) error {
		backend, ok := config.Sandbox.Backends[opts.Backend]
		if !ok || backend.Kind != "substrate" || backend.Options == nil {
			return fmt.Errorf("--model-only requires a configured substrate backend, got %q", opts.Backend)
		}
		return opts.applyModels(backend.Options)
	})
}

func promptSubstrateModels(cmd *cobra.Command, ask substrateForm, modelOnly bool) error {
	config, _, err := captainconfig.Load()
	if err != nil {
		return err
	}
	name := cmd.Flag("backend-name").Value.String()
	backend := config.Sandbox.Backends[name]
	if modelOnly && backend.Kind != "substrate" {
		return fmt.Errorf("choose an existing substrate backend with --backend-name")
	}
	template, _ := backend.Options["template"].(string)
	if !modelOnly && cmd.Flag("template").Value.String() != "" {
		template = cmd.Flag("template").Value.String()
	}
	form, err := substrateModelForm(cmd, backend.Options, template)
	if err != nil {
		return err
	}
	form.Title = "Model access for " + name
	answer, err := ask(cmd.Context(), form)
	if err != nil {
		return err
	}
	for key := range form.Default {
		if key == "codex-login" {
			login, _ := answer[key].(bool)
			if err := cmd.Flags().Set(key, fmt.Sprint(login)); err != nil {
				return err
			}
			continue
		}
		value, _ := answer[key].(string)
		if key == "egress" && strings.TrimSpace(value) == "" && backend.Options["egress"] != nil {
			value = "none"
		}
		if err := cmd.Flags().Set(key, value); err != nil {
			return err
		}
	}
	return nil
}

func substrateModelForm(cmd *cobra.Command, options map[string]any, template string) (clicky.PromptFormOptions, error) {
	fields := map[string]any{}
	defaults := map[string]any{}
	var order []string
	add := func(key, title, value string) {
		flag := cmd.Flag(key)
		if flag.Changed {
			value = flag.Value.String()
		}
		fields[key] = map[string]any{"type": "string", "title": title, "description": flag.Usage}
		defaults[key] = value
		order = append(order, key)
	}
	entries, _ := options["credentials"].([]any)
	for _, field := range modelURIFlags {
		var value string
		for _, entry := range entries {
			if field.provider == "anthropic" && (cmd.Flag("anthropic-api-key-uri").Changed || cmd.Flag("anthropic-oauth-token-uri").Changed || cmd.Flag("claude-setup-token").Changed) {
				break
			}
			c, _ := entry.(map[string]any)
			if c["provider"] == field.provider && c["auth"] == field.auth {
				value, _ = c["uri"].(string)
			}
		}
		add(field.key, field.label, value)
		fields[field.key].(map[string]any)["pattern"] = `^$|^ate-secret://[^/\s]+/\S+$`
	}
	add("claude-setup-token", "Claude setup token destination (namespace/secret)", "")
	secret, _ := options["codexAuthSecret"].(string)
	add("codex-auth-secret", "Codex auth Secret", secret)
	login, err := cmd.Flags().GetBool("codex-login")
	if err != nil {
		return clicky.PromptFormOptions{}, err
	}
	fields["codex-login"] = map[string]any{"type": "boolean", "title": "Create or renew Codex login", "description": cmd.Flag("codex-login").Usage}
	defaults["codex-login"] = login
	order = append(order, "codex-login")
	bundle, _ := options["trustBundle"].(string)
	if bundle == "" && template == "gavel-runner" {
		bundle = substraterun.GavelTrustBundle
	}
	add("trust-bundle", "Gateway CA path", bundle)
	var hosts []string
	if raw := options["egress"]; raw != nil {
		data, err := json.Marshal(raw)
		if err != nil {
			return clicky.PromptFormOptions{}, err
		}
		if err := json.Unmarshal(data, &hosts); err != nil {
			return clicky.PromptFormOptions{}, fmt.Errorf("read egress: %w", err)
		}
	}
	add("egress", "Extra egress hosts", strings.Join(hosts, ", "))
	schema, err := json.Marshal(map[string]any{"type": "object", "properties": fields, "x-order": order})
	return clicky.PromptFormOptions{Schema: schema, Default: defaults}, err
}
