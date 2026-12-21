package substraterun

import (
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var _ = Describe("Substrate backend inventory", func() {
	It("retains the atespace inventory when listing workers is denied", func(ctx SpecContext) {
		const atespace, template, environment = "ate-env", "captain-runner", "captain-run-abc"
		server := substratetest.Start(GinkgoTB())
		server.RefuseListWorkers = status.Error(codes.PermissionDenied, `lacks "can_list_workers" on "global:root"`)
		server.AddTemplate(atespace, template, substrate.Size{CPUMillicores: 2000, MemoryBytes: 4 << 30})
		options := server.Options()
		options.Template = template
		client, err := substrate.Dial(options)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		_, err = client.Create(ctx, substrate.Environment{ID: environment})
		Expect(err).NotTo(HaveOccurred())

		cluster, err := InspectBackend(ctx, backend(map[string]any{"envAPI": options.EnvAPI, "control": options.Control}))

		Expect(err).NotTo(HaveOccurred())
		Expect(cluster).To(MatchAllFields(Fields{
			"Atespace":          Equal(atespace),
			"WorkersRestricted": BeTrue(),
			"Workers":           BeEmpty(),
			"Templates":         Equal([]ClusterTemplate{{Name: template, CPUMillicores: 2000, MemoryBytes: 4 << 30}}),
			"Environments": ConsistOf(MatchFields(IgnoreExtras, Fields{
				"Atespace": Equal(atespace), "Name": Equal(environment), "Template": Equal(template), "State": Equal("running"),
			})),
		}))
	})

	It("returns unexpected worker-list failures", func(ctx SpecContext) {
		server := substratetest.Start(GinkgoTB())
		server.RefuseListWorkers = status.Error(codes.Unavailable, "worker inventory unavailable")
		options := server.Options()

		_, err := InspectBackend(ctx, backend(map[string]any{"envAPI": options.EnvAPI, "control": options.Control}))

		Expect(status.Code(err)).To(Equal(codes.Unavailable))
		Expect(err).To(MatchError(ContainSubstring("worker inventory unavailable")))
	})
})
