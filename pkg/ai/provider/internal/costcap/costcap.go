// Package costcap enforces budget.cost on the API providers, whose model and
// tool loop runs in this process with no agent of its own to stop it.
package costcap

import (
	"fmt"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/pricing"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/commons/logger"
)

var log = logger.GetLogger("ai")

// Cap is the most one run may spend on a model. The zero value caps nothing.
type Cap struct {
	usd   float64
	rates pricing.ModelInfo
}

// New caps a run at the request's budget.cost, else the provider config's.
// Pricing is best effort across captain, so a model with no known price still
// runs; the cap then cannot be computed, which is warned about.
func New(request, config api.Budget, provider *ai.ModelProvider, model string) Cap {
	c := Cap{usd: request.Cost}
	if c.usd <= 0 {
		c.usd = config.Cost
	}
	if c.usd <= 0 {
		return Cap{}
	}
	for _, id := range ai.PricingIDs(provider, model) {
		if rates, ok := pricing.LookupModelInfo(id); ok {
			c.rates = rates
			break
		}
	}
	if c.rates.InputPrice == 0 && c.rates.OutputPrice == 0 {
		log.Warnf("budget.cost $%.4f is not enforced: model %q has no known price", c.usd, model)
	}
	return c
}

// Check refuses another model call once spent has reached the cap.
func (c Cap) Check(spent ai.Usage) error {
	if c.usd <= 0 {
		return nil
	}
	cost := c.rates.Cost(spent.InputTokens, spent.OutputTokens, spent.ReasoningTokens, spent.CacheReadTokens, spent.CacheWriteTokens).TotalCost
	if cost >= c.usd {
		return fmt.Errorf("%w: spent $%.4f of $%.4f budget", ai.ErrBudgetExceeded, cost, c.usd)
	}
	return nil
}
