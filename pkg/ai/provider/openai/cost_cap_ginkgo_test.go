package openai

import (
	"context"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/aimock/openaimock"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("OpenAI cost cap", func() {
	DescribeTable("makes no further model call once spend reaches the cap, and reports what was spent", func(ctx SpecContext, buffered bool) {
		scenario, err := aimock.Parse([]byte(`openai:
  - respond:
      function_call: {name: lookup, call_id: call_lookup, arguments: {key: alpha}}
      usage: {input: 20, output: 5}
  - match: {tool_result_for: lookup}
    respond:
      text: Found it.
      usage: {input: 30, output: 7}
`))
		Expect(err).NotTo(HaveOccurred())
		server, err := openaimock.Start(openaimock.Options{Scenario: scenario})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(server.Close)
		provider, err := New(ai.Config{
			Model:  api.Model{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeAPI},
			APIKey: aimock.DummyKey, APIURL: server.APIURL(),
			Tools: []api.ToolDefinition{{
				Name: "lookup", DefaultPermission: api.ToolPolicyAllow,
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"}}},
				Handler:     func(context.Context, map[string]any) (any, error) { return "found", nil },
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		spent := ai.Usage{InputTokens: 20, OutputTokens: 5}
		price := ai.PriceUsage(ai.OpenAI, "gpt-5", spent, 0).Total()

		request := ai.Request{Prompt: api.Prompt{User: "Find alpha."}, Budget: api.Budget{Cost: price}}

		if buffered {
			response, err := provider.Execute(ctx, request)
			Expect(err).To(MatchError(ai.ErrBudgetExceeded))
			Expect(server.Remaining()).To(HaveLen(1))
			Expect(response.Usage).To(Equal(spent))
			Expect(response.CostUSD).To(BeNumerically("~", price, 1e-12))
			return
		}
		events, err := provider.ExecuteStream(ctx, request)
		Expect(err).NotTo(HaveOccurred())
		var final ai.Event
		for event := range events {
			if event.Kind == ai.EventResult || event.Kind == ai.EventError {
				final = event
			}
		}

		Expect(server.Remaining()).To(HaveLen(1))
		Expect(final.Kind).To(Equal(ai.EventError))
		Expect(final.Raw).To(MatchError(ai.ErrBudgetExceeded))
		Expect(final.Usage).To(Equal(&spent))
		Expect(final.CostUSD).To(BeNumerically("~", price, 1e-12))
	}, Entry("streamed", false), Entry("buffered", true))
})
