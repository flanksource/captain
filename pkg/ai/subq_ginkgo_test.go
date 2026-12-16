package ai

import (
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("SubQ availability", func(key, binary string, state api.AvailabilityState) {
	probe := fakeProbe(map[string]string{"SUBQ_API_KEY": key, "ANTHROPIC_API_KEY": "unrelated"}, map[string]string{"claude": binary}, nil, GinkgoT().TempDir())
	adapters, err := ProbeAdapters(WhoamiOptions{Provider: "subq", Models: true}, probe)
	Expect(err).NotTo(HaveOccurred())
	Expect(adapters).To(HaveLen(1))
	Expect(adapters[0].Models).To(ContainElement("subq-savant-latest"))
	Expect(AvailabilityForAdapter(adapters[0]).State).To(Equal(state))
	var found *ModelInfo
	for _, m := range CatalogInfoFromAdapters(adapters) {
		if m.Provider == "subq" {
			found = &m
		}
	}
	Expect(found).NotTo(BeNil())
	Expect(found.ContextWindow).To(Equal(4000000))
	Expect(found.Availability.State).To(Equal(state))
}, Entry("without a key", "", "/bin/claude", api.AvailabilityMissingCredential),
	Entry("without Claude", "example", "", api.AvailabilityMissingExecutable),
	Entry("with Claude and a key", "example", "/bin/claude", api.AvailabilityAvailable))
