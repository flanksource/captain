package costcap

import (
	"errors"
	"net/http"
	"testing"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/pricing"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestCostCap(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Cost cap")
}

type pricingRequests int

func (n *pricingRequests) RoundTrip(*http.Request) (*http.Response, error) {
	*n++
	return nil, errors.New("unexpected pricing request")
}

var _ = Describe("Cost cap", func() {
	It("uses bundled rates without fetching pricing on a cold cache", func() {
		GinkgoT().Setenv("XDG_CACHE_HOME", GinkgoT().TempDir())
		var requests pricingRequests
		original := http.DefaultTransport
		DeferCleanup(func() { http.DefaultTransport = original })
		http.DefaultTransport = &requests

		limit := New(api.Budget{Cost: 5}, api.Budget{}, ai.Anthropic, "claude-opus-5")
		Expect(limit.Check(ai.Usage{InputTokens: 1_000_000})).To(MatchError(ai.ErrBudgetExceeded))
		Expect(requests).To(BeZero())
	})

	It("keeps the loaded provider rates for the run across registry updates", func() {
		const id = "openai/test-cap"
		pricing.MergeModel(id, pricing.ModelInfo{OutputPrice: 2, CacheReadsPrice: 1, CacheWritesPrice: 3}, pricing.MergeOverlay)
		limit := New(api.Budget{Cost: 6}, api.Budget{}, ai.OpenAI, "test-cap")
		pricing.MergeModel(id, pricing.ModelInfo{OutputPrice: 1}, pricing.MergeOverlay)
		spent := ai.Usage{ReasoningTokens: 1_000_000, CacheReadTokens: 1_000_000, CacheWriteTokens: 1_000_000}
		Expect(limit.Check(spent)).To(MatchError(ai.ErrBudgetExceeded))
	})
})
