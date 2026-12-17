package registry

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// catalogModel is a model the embedded catalog knows on anthropic api, so the
// specs below exercise the "known" branch of ResolveEffort rather than the
// permissive unknown-model one.
const catalogModel = "claude-opus-5"

var _ = Describe("effort resolution under an opt-out set", func() {
	disable := func(efforts ...string) {
		SetDisabled(NewDisabledSet(nil, nil, nil, nil, efforts))
		DeferCleanup(func() { SetDisabled(DisabledSet{}) })
	}

	It("leaves a known model's tiers alone when nothing is disabled", func() {
		supported, _, ok := ModelEfforts(Anthropic, ModeAPI, catalogModel)

		Expect(ok).To(BeTrue())
		Expect(supported).To(ContainElement(EffortMax))
	})

	It("prunes disabled tiers from a known model's supported list", func() {
		disable("max", "xhigh")

		supported, _, ok := ModelEfforts(Anthropic, ModeAPI, catalogModel)

		Expect(ok).To(BeTrue())
		Expect(supported).NotTo(ContainElements(EffortMax, EffortXHigh))
		Expect(supported).To(ContainElement(EffortHigh))
	})

	It("uses the middle enabled tier when a known model has no default", func() {
		disable("max", "xhigh")

		Expect(ResolveEffort(Anthropic, ModeAPI, catalogModel, EffortMax)).To(Equal(EffortMedium))
	})

	It("uses the lower middle when the declared default is disabled", func() {
		disable("high")
		Expect(ResolveEffort(SubQ, ModeCLI, "subq-savant-latest", EffortMedium)).To(Equal(EffortLow))
	})

	DescribeTable("resolves compact selectors", func(selector string, expected Effort) {
		model, err := ResolveModel(Model{Name: selector})
		Expect(err).NotTo(HaveOccurred())
		Expect(model.Effort).To(Equal(expected))
	},
		Entry("Savant medium", "cli:subq:medium", EffortHigh),
		Entry("Savant xhigh", "cli:subq:xhigh", EffortMax),
		Entry("Savant unknown tier uses its default", "cli:subq:ultra", EffortHigh),
		Entry("Sol prefers its default over the median", "agent:sol:ultra", EffortMedium),
	)

	It("uses an enabled default for a disabled request", func() {
		disable("low")
		Expect(ResolveEffort(SubQ, ModeCLI, "subq-savant-latest", EffortLow)).To(Equal(EffortHigh))
	})

	It("keeps an enabled tier on a known model untouched", func() {
		disable("max")

		Expect(ResolveEffort(Anthropic, ModeAPI, catalogModel, EffortLow)).To(Equal(EffortLow))
	})

	It("errors when every tier a known model supports is disabled", func() {
		disable("low", "medium", "high", "xhigh", "max", "ultra")

		_, err := ResolveEffort(Anthropic, ModeAPI, catalogModel, EffortHigh)

		Expect(err).To(MatchError(ContainSubstring("ai.disabled.efforts")))
	})

	It("keeps an unknown model's requested tier when it is enabled", func() {
		disable("ultra")

		Expect(ResolveEffort(Anthropic, ModeAPI, "some-unreleased-model", EffortHigh)).To(Equal(EffortHigh))
	})

	It("degrades an unknown model's disabled tier to the nearest enabled one below it", func() {
		disable("high")

		Expect(ResolveEffort(Anthropic, ModeAPI, "some-unreleased-model", EffortHigh)).To(Equal(EffortMedium))
	})

	It("degrades upward when nothing is enabled below the requested tier", func() {
		disable("low", "medium")

		Expect(ResolveEffort(Anthropic, ModeAPI, "some-unreleased-model", EffortLow)).To(Equal(EffortHigh))
	})

	It("errors on an unknown model when no tier is left enabled", func() {
		disable("low", "medium", "high", "xhigh", "max", "ultra")

		_, err := ResolveEffort(Anthropic, ModeAPI, "some-unreleased-model", EffortHigh)

		Expect(err).To(MatchError(ContainSubstring("no tier is left enabled")))
	})

	It("never degrades EffortNone, which asks for the backend default", func() {
		disable("low", "medium", "high", "xhigh", "max", "ultra")

		Expect(ResolveEffort(Anthropic, ModeAPI, catalogModel, EffortNone)).To(Equal(EffortNone))
	})
})
