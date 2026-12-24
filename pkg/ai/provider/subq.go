package provider

import (
	"fmt"
	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/provider/clauderouter"
	"github.com/flanksource/captain/pkg/api"
	"strings"
)

func newSubQ(cfg ai.Config) (ai.Provider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("%w: SubQ requires a vault token or SUBQ_API_KEY", ai.ErrNoAPIKey)
	}
	model, ok := ai.SubQ.Lookup(cfg.Model.Name)
	if !ok {
		return nil, fmt.Errorf("unknown SubQ model %q", cfg.Model.Name)
	}
	if sandbox := cfg.ResolvedSandbox(); sandbox != nil && sandbox.Kind != api.SandboxOff && sandbox.Kind != api.SandboxNative {
		return nil, fmt.Errorf("SubQ requires local Claude Code access to the loopback router, unsupported sandbox %q", sandbox.Kind)
	}
	if cfg.APIURL == "" {
		cfg.APIURL = "https://api.subq.ai/v1"
	}
	cli := NewClaudeCLI(cfg)
	cli.route = &clauderouter.Config{Model: model.ID, ContextWindow: model.ContextWindow, APIKey: cfg.APIKey, APIURL: cfg.APIURL, Effort: string(cfg.Model.Effort)}
	return cli, nil
}
