package api

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Spec variables layering", func() {
	const hostName, promptName, requestName = "gavel", "ship.prompt", "request"

	It("composes host < prompt < request with per-variable provenance", func() {
		composed, err := ComposeSpecLayers(ResolveSpecOptions{Layers: []SpecLayer{
			RequestSpecLayer(requestName, Spec{Variables: map[string]any{"land": "none"}}),
			PromptSpecLayer(promptName, Spec{Variables: map[string]any{"land": "pr", "method": "squash"}}),
			HostSpecLayer(hostName, Spec{Variables: map[string]any{"gavelExecutable": "/bin/gavel", "method": "merge"}}),
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(composed.Spec.Variables).To(Equal(map[string]any{"gavelExecutable": "/bin/gavel", "land": "none", "method": "squash"}))
		Expect(composed.Provenance["/variables/gavelExecutable"].Source.Name).To(Equal(hostName))
		Expect(composed.Provenance["/variables/method"].Source.Name).To(Equal(promptName))
		Expect(composed.Provenance["/variables/land"].Source.Name).To(Equal(requestName))
	})

	It("lets an explicitly empty request value replace a default", func() {
		var request Spec
		Expect(json.Unmarshal([]byte(`{"variables":{"land":"","dryRun":false}}`), &request)).To(Succeed())
		composed, err := ComposeSpecLayers(ResolveSpecOptions{Layers: []SpecLayer{
			PromptSpecLayer(promptName, Spec{Variables: map[string]any{"land": "pr", "dryRun": true}}),
			RequestSpecLayer(requestName, request),
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(composed.Spec.Variables).To(Equal(map[string]any{"land": "", "dryRun": false}))
	})

	It("round-trips through the spec codec", func() {
		data, err := json.Marshal(Spec{Variables: map[string]any{"subject": "design"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(MatchJSON(`{"variables":{"subject":"design"}}`))
		var decoded Spec
		Expect(json.Unmarshal(data, &decoded)).To(Succeed())
		Expect(decoded.Variables).To(Equal(map[string]any{"subject": "design"}))
	})
})
