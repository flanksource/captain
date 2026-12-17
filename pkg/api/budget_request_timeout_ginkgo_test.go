// Specs for budget.requestTimeout: how long one request to a model provider's API may take, which
// the runtimes that can apply it do and the rest warn that they don't.
package api_test

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/api"
)

var _ = Describe("budget.requestTimeout", func() {
	It("parses as a duration, with none declared as zero", func() {
		Expect(api.Budget{}.ParseRequestTimeout()).To(BeZero())
		Expect(api.Budget{RequestTimeout: "90s"}.ParseRequestTimeout()).To(Equal(90 * time.Second))
	})

	DescribeTable("refuses a value that can't bound a request",
		func(value, reason string) {
			err := api.Budget{RequestTimeout: value}.Validate()
			Expect(err).To(MatchError(ContainSubstring(reason)))
			Expect(err).To(MatchError(ContainSubstring(`invalid budget requestTimeout "` + value + `"`)))
		},
		Entry("unparseable", "soon", "invalid duration"),
		Entry("zero", "0s", "must be > 0"),
		Entry("negative", "-1m", "must be > 0"),
	)

	It("warns that a Codex run, or a Codex fallback, doesn't apply it", func() {
		spec := api.Spec{
			Model: api.Model{Name: "claude-sonnet-4-6", Provider: api.Anthropic, Mode: api.ModeAgent,
				Fallbacks: []api.Model{{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeAgent}}},
			Budget: api.Budget{RequestTimeout: "2m"},
		}
		warnings, err := api.ValidateRuntimeSpec(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(warnings).To(ConsistOf(`fallback[0] "gpt-5": budget.requestTimeout 2m is not applied by openai agent: Codex takes no per-request timeout from captain, so its requests keep Codex's own`))

		spec.Model, spec.Fallbacks = api.Model{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeCLI}, nil
		warnings, err = api.ValidateRuntimeSpec(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(warnings).To(ConsistOf(`budget.requestTimeout 2m is not applied by openai cli: Codex takes no per-request timeout from captain, so its requests keep Codex's own`))
	})

	It("doesn't warn for the runtimes that apply it", func() {
		for _, model := range []api.Model{
			{Name: "claude-sonnet-4-6", Provider: api.Anthropic, Mode: api.ModeAgent},
			{Name: "claude-sonnet-4-6", Provider: api.Anthropic, Mode: api.ModeCLI},
			{Name: "claude-sonnet-4-6", Provider: api.Anthropic, Mode: api.ModeAPI},
			{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeAPI},
		} {
			warnings, err := api.ValidateRuntimeSpec(api.Spec{Model: model, Budget: api.Budget{RequestTimeout: "2m"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(warnings).To(BeEmpty(), "%s %s", model.Provider.Name, model.Mode)
		}
	})

	It("is in the runtime schema of the runtimes that apply it, and only theirs", func() {
		budget := func(provider *api.ModelProvider, mode api.RuntimeMode) map[string]any {
			properties, _ := runtimeSchemaProperty(api.RuntimeSchemaFor(provider, mode), "budget")["properties"].(map[string]any)
			return properties
		}
		Expect(budget(api.Anthropic, api.ModeAgent)).To(HaveKey("requestTimeout"))
		Expect(budget(api.Anthropic, api.ModeCLI)).To(HaveKey("requestTimeout"))
		Expect(budget(api.OpenAI, api.ModeAPI)).To(HaveKey("requestTimeout"))
		Expect(budget(api.OpenAI, api.ModeAgent)).NotTo(HaveKey("requestTimeout"))
		Expect(budget(api.OpenAI, api.ModeCLI)).NotTo(HaveKey("requestTimeout"))
	})
})
