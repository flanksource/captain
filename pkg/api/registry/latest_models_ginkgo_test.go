package registry

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("current preferred models", func() {
	DescribeTable("resolves provider picks on their supported runtimes", func(provider *Provider, mode RuntimeMode, token, want string) {
		resolved, ok := provider.ResolveExact(mode, token)
		Expect(ok).To(BeTrue())
		Expect(resolved).To(Equal(want))
	},
		Entry("Codex agent", OpenAI, ModeAgent, "codex", "gpt-6.2-sol"),
		Entry("Codex CLI", OpenAI, ModeCLI, "codex", "gpt-6.2-sol"),
		Entry("Codex cmux", OpenAI, ModeCmux, "codex", "gpt-6.2-sol"),
		Entry("Codex API", OpenAI, ModeAPI, "codex", "gpt-6.2-sol"),
		Entry("Codex Sol alias", OpenAI, ModeCLI, "sol", "gpt-6.2-sol"),
		Entry("Explicit previous Sol", OpenAI, ModeAPI, "gpt-6.1-sol", "gpt-6.1-sol"),
		Entry("Explicit previous Astra", OpenAI, ModeAPI, "gpt-6-astra", "gpt-6-astra"),
		Entry("Codex Luna alias", OpenAI, ModeCmux, "luna", "gpt-6-luna"),
		Entry("Claude agent", Anthropic, ModeAgent, "claude", "claude-opus-5-6"),
		Entry("Claude Opus", Anthropic, ModeAPI, "opus", "claude-opus-5-6"),
		Entry("Claude Sonnet", Anthropic, ModeAPI, "sonnet", "claude-sonnet-5-6"),
		Entry("DeepSeek", DeepSeek, ModeAPI, "deepseek", "deepseek-flash"),
		Entry("Gemini API", Google, ModeAPI, "gemini", "gemini-3.8-flash"),
		Entry("Gemini CLI", Google, ModeCLI, "gemini", "gemini-3.8-flash"),
	)

	DescribeTable("publishes preferred models with current list prices", func(provider *Provider, id string, priority int, cost ModelCost) {
		model, ok := provider.Lookup(id)
		Expect(ok).To(BeTrue())
		Expect(model.Preferred).To(BeTrue())
		Expect(model.Priority).To(Equal(priority))
		Expect(model.Cost).To(Equal(&cost))
	},
		Entry("Astra", OpenAI, "gpt-6.3-astra", 2, ModelCost{Input: 8, Output: 40, CacheRead: 0.4, CacheWrite: 10}),
		Entry("Sol", OpenAI, "gpt-6.2-sol", 1, ModelCost{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5}),
		Entry("Luna", OpenAI, "gpt-6-luna", 3, ModelCost{Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125}),
		Entry("Opus", Anthropic, "claude-opus-5-6", 1, ModelCost{Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5}),
		Entry("Sonnet", Anthropic, "claude-sonnet-5-6", 0, ModelCost{Input: 2, Output: 10, CacheRead: 0.1, CacheWrite: 2.5}),
		Entry("Flash", DeepSeek, "deepseek-flash", 1, ModelCost{Input: 0.15, Output: 0.6, CacheRead: 0.003}),
		Entry("DeepSeek V4 Pro", DeepSeek, "deepseek-v4-pro", 0, ModelCost{Input: 0.66, Output: 1.98, CacheRead: 0.022}),
		Entry("Gemini 3.8 Flash", Google, "gemini-3.8-flash", 1, ModelCost{Input: 1.5, Output: 7.5, CacheRead: 0.15}),
		Entry("Gemini 4 Carbon", Google, "gemini-4-carbon", 2, ModelCost{Input: 4, Output: 20, CacheRead: 0.2}),
		Entry("Gemini 4 Neon", Google, "gemini-4-neon", 3, ModelCost{Input: 3, Output: 15, CacheRead: 0.15}),
		Entry("Gemini Helium", Google, "gemini-helium", 4, ModelCost{Input: 1.5, Output: 7.5, CacheRead: 0.075}),
	)

	It("keeps older generations available without preferring them", func() {
		for _, id := range []string{"gpt-6.2-astra", "gemini-4-argon", "gemini-4-hydrogen", "gpt-6-sol", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna", "claude-opus-5-5", "claude-sonnet-5-5", "claude-opus-5", "claude-sonnet-5", "claude-fable-5", "claude-opus-4-8", "gemini-3.7-flash", "gemini-3.6-flash", "gemini-3.5-flash"} {
			provider, err := ProviderFor(id)
			Expect(err).NotTo(HaveOccurred())
			model, ok := provider.Lookup(id)
			Expect(ok).To(BeTrue())
			Expect(model.Preferred).To(BeFalse())
		}
	})

	It("uses Opus 5.6's documented default effort", func() {
		model, ok := Anthropic.Lookup("claude-opus-5-6")
		Expect(ok).To(BeTrue())
		Expect(model.DefaultEffort).To(Equal(EffortMedium))
		Expect(model.AdaptiveThinking).To(BeTrue())
	})
})
