package substraterun

import (
	"testing"

	"github.com/flanksource/captain/pkg/captainconfig"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestSubstrateRun(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Substrate Run")
}

var _ = Describe("sandbox substrate list", func() {
	It("lists only substrate backends by name with effective settings and the selected default", func() {
		defaults := captainconfig.SandboxDefaults{
			Default: "west",
			Backends: map[string]captainconfig.SandboxBackend{
				"west": {Kind: "substrate", Options: map[string]any{
					"envAPI": "west:443", "control": "west-api:443", "template": "runner", "atespace": "ci",
				}},
				"local": {Kind: "docker"},
				"east": {Kind: "substrate", Options: map[string]any{
					"envAPI": "east:443", "control": "east-api:443", "template": "dev",
				}},
			},
		}

		Expect(ListBackends(defaults)).To(Equal([]BackendSummary{
			{Name: "east", Atespace: "ate-env", Template: "dev", EnvAPI: "east:443", Control: "east-api:443"},
			{Name: "west", Default: true, Atespace: "ci", Template: "runner", EnvAPI: "west:443", Control: "west-api:443"},
		}))
	})

	It("returns an empty list without configured backends", func() {
		Expect(ListBackends(captainconfig.SandboxDefaults{})).To(Equal([]BackendSummary{}))
	})

	It("identifies the backend with invalid settings", func() {
		_, err := ListBackends(captainconfig.SandboxDefaults{Backends: map[string]captainconfig.SandboxBackend{
			"broken": {Kind: "substrate"},
		}})
		Expect(err).To(MatchError(ContainSubstring(`sandbox backend "broken": envAPI is required`)))
	})
})
