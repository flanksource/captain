package registry

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SubQ", func() {
	It("resolves Savant through the Claude CLI only", func() {
		for _, token := range []string{"subq", "cli:subq:max", "subq-savant-latest", "subq/subq-savant-latest"} {
			m, err := ResolveModel(Model{Name: token})
			Expect(err).NotTo(HaveOccurred())
			Expect(m.Name).To(Equal("subq-savant-latest"))
			Expect(RuntimeOf(m.Provider, m.Mode)).To(Equal(Runtime{Provider: "subq", Mode: ModeCLI}))
			tiers, def, ok := ModelEfforts(m.Provider, m.Mode, m.Name)
			Expect(ok).To(BeTrue())
			Expect(tiers).To(Equal([]Effort{EffortLow, EffortHigh, EffortMax}))
			Expect(def).To(Equal(EffortHigh))
		}
		_, err := ResolveModel(Model{Name: "api:subq"})
		Expect(err).To(HaveOccurred())
	})
})
