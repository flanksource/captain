package genkit

import (
	"context"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Genkit cost cap", func() {
	const lookupThenAnswer = `anthropic:
  - respond:
      tool_use: {name: lookup, id: toolu_lookup, input: {key: alpha}}
      usage: {input: 20, output: 5}
  - match: {tool_result_for: lookup}
    respond:
      text: Found it.
      usage: {input: 30, output: 7}
`
	firstTurn := ai.Usage{InputTokens: 20, OutputTokens: 5}
	bothTurns := ai.Usage{InputTokens: 50, OutputTokens: 12}

	// run streams the two-call tool loop and returns its terminal event, how
	// many times the tool ran and how many model calls were left unmade.
	run := func(ctx context.Context, model string, request, config api.Budget) (ai.Event, int, int) {
		provider, server := newBufferedAnthropicProvider(lookupThenAnswer)
		toolRuns := 0
		provider.cfg.Tools = []api.ToolDefinition{{
			Name: "lookup", DefaultPermission: api.ToolPolicyAllow,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"}}},
			Handler:     func(context.Context, map[string]any) (any, error) { toolRuns++; return "found", nil },
		}}
		provider.cfg.Model.Name, provider.cfg.Budget = model, config
		spec := bufferedAnthropicRequest(api.Prompt{User: "Find alpha."})
		spec.Budget = request
		events, err := provider.ExecuteStream(ctx, spec)
		Expect(err).NotTo(HaveOccurred())
		var final ai.Event
		for event := range events {
			if event.Kind == ai.EventResult || event.Kind == ai.EventError {
				final = event
			}
		}
		return final, toolRuns, len(server.Remaining())
	}
	price := func(usage ai.Usage) float64 {
		return ai.PriceUsage(ai.Anthropic, bufferedAnthropicModel, usage, 0).Total()
	}

	DescribeTable("makes no further model call once spend reaches the cap, and reports what was spent",
		func(ctx SpecContext, onConfig bool) {
			budget := api.Budget{Cost: price(firstTurn)}
			request, config := budget, api.Budget{Cost: 100}
			if onConfig {
				request, config = api.Budget{}, budget
			}
			final, toolRuns, unmade := run(ctx, bufferedAnthropicModel, request, config)

			Expect(unmade).To(Equal(1))
			Expect(toolRuns).To(Equal(1))
			Expect(final.Kind).To(Equal(ai.EventError))
			Expect(final.Raw).To(MatchError(ai.ErrBudgetExceeded))
			Expect(final.Error).To(MatchRegexp(`budget exceeded: spent \$0\.\d{4} of \$0\.\d{4} budget`))
			Expect(final.Usage).To(Equal(&firstTurn))
			Expect(final.CostUSD).To(BeNumerically("~", price(firstTurn), 1e-12))
		},
		Entry("set on the request", false),
		Entry("set on the provider config only", true),
	)

	It("returns the spend beside the error from a buffered run", func(ctx SpecContext) {
		provider, server := newBufferedAnthropicProvider(lookupThenAnswer)
		provider.cfg.Tools = []api.ToolDefinition{{
			Name: "lookup", DefaultPermission: api.ToolPolicyAllow,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"}}},
			Handler:     func(context.Context, map[string]any) (any, error) { return "found", nil },
		}}
		spec := bufferedAnthropicRequest(api.Prompt{User: "Find alpha."})
		spec.Budget.Cost = price(firstTurn)

		response, err := provider.Execute(ctx, spec)

		Expect(err).To(MatchError(ai.ErrBudgetExceeded))
		Expect(ai.IsFallbackEligible(err)).To(BeFalse())
		Expect(server.Remaining()).To(HaveLen(1))
		Expect(response).NotTo(BeNil())
		Expect(response.Usage).To(Equal(firstTurn))
		Expect(response.CostUSD).To(BeNumerically("~", price(firstTurn), 1e-12))
	})

	DescribeTable("finishes a run the cap does not stop", func(ctx SpecContext, model string, budget func() api.Budget) {
		final, _, unmade := run(ctx, model, budget(), api.Budget{})

		Expect(final.Kind).To(Equal(ai.EventResult), final.Error)
		Expect(unmade).To(BeZero())
		Expect(final.Usage).To(Equal(&bothTurns))
	},
		Entry("no cap", bufferedAnthropicModel, func() api.Budget { return api.Budget{} }),
		Entry("a cap the first reply stays under", bufferedAnthropicModel, func() api.Budget { return api.Budget{Cost: price(firstTurn) * 1.01} }),
		Entry("a model with no known price", "unpriced-model", func() api.Budget { return api.Budget{Cost: 1e-9} }),
	)
})
