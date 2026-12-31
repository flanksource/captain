package api

import (
	"fmt"
	"time"
)

// Budget caps a run's resource consumption. The zero value is unbounded.
type Budget struct {
	// Cost is the maximum spend in USD; 0 = no ceiling. Enforced by aborting once
	// accumulated spend would exceed it. (legacy ai.Config.BudgetUSD)
	Cost float64 `json:"cost,omitempty" yaml:"cost,omitempty" jsonschema:"minimum=0" pretty:"label=Budget USD"`

	// MaxTokens caps output tokens per model call; 0 = runtime default.
	// (legacy ai.Request.MaxTokens / ai.Config.MaxTokens)
	MaxTokens int `json:"maxTokens,omitempty" yaml:"maxTokens,omitempty" jsonschema:"minimum=0" pretty:"label=Max Tokens"`

	// MaxResultTokens sets the default estimated token limit per MCP tool result.
	MaxResultTokens int `json:"maxResultTokens,omitempty" yaml:"maxResultTokens,omitempty" jsonschema:"minimum=0" pretty:"label=Max Result Tokens"`

	// MaxTurns caps agent turns; 0 = runtime default.
	MaxTurns int `json:"maxTurns,omitempty" yaml:"maxTurns,omitempty" jsonschema:"minimum=0,maximum=100" pretty:"label=Max Turns"`

	// Timeout caps the overall request duration. Empty means caller default.
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty" pretty:"label=Timeout"`

	// RequestTimeout caps one request to the model provider's API, after which
	// the agent or client gives it up and retries it; Timeout still bounds the
	// whole run. Empty means the runtime's own default. Claude runs and
	// captain's API mode apply it; Codex doesn't, and warns.
	RequestTimeout string `json:"requestTimeout,omitempty" yaml:"requestTimeout,omitempty" pretty:"label=Request Timeout"`
}

// Validate rejects negative ceilings (fail loud).
func (b Budget) Validate() error {
	if b.Cost < 0 {
		return fmt.Errorf("invalid budget cost %v (must be >= 0)", b.Cost)
	}
	if b.MaxTokens < 0 {
		return fmt.Errorf("invalid maxTokens %d (must be >= 0)", b.MaxTokens)
	}
	if b.MaxResultTokens < 0 {
		return fmt.Errorf("invalid maxResultTokens %d (must be >= 0)", b.MaxResultTokens)
	}
	if b.MaxTurns < 0 || b.MaxTurns > 100 {
		return fmt.Errorf("invalid maxTurns %d (valid: 0-100, 0=runtime default)", b.MaxTurns)
	}
	if _, err := b.ParseTimeout(); err != nil {
		return err
	}
	if _, err := b.ParseRequestTimeout(); err != nil {
		return err
	}
	return nil
}

// ParseTimeout resolves Timeout to a duration. Zero means "no bound declared" —
// the caller's own default applies. An unparseable or non-positive value is an
// error rather than a silent fallback: a declared ceiling that quietly does
// nothing is worse than no ceiling, because it reads as enforced.
func (b Budget) ParseTimeout() (time.Duration, error) {
	return parseBudgetDuration("timeout", b.Timeout)
}

// ParseRequestTimeout resolves RequestTimeout to a duration, zero when none is
// declared, refusing a value that can't bound a request as ParseTimeout does.
func (b Budget) ParseRequestTimeout() (time.Duration, error) {
	return parseBudgetDuration("requestTimeout", b.RequestTimeout)
}

func parseBudgetDuration(field, value string) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid budget %s %q: %w", field, value, err)
	}
	if duration <= 0 {
		return 0, fmt.Errorf("invalid budget %s %q (must be > 0)", field, value)
	}
	return duration, nil
}
