// Specs for how a Claude Agent run applies budget.requestTimeout: initialize hands the bridge
// API_TIMEOUT_MS, which it starts Claude Code with.
package claudeagent

import (
	"encoding/json"
	"os/exec"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
)

var _ = Describe("Claude Agent budget.requestTimeout", func() {
	It("hands the bridge API_TIMEOUT_MS to start Claude Code with", func() {
		params, err := (&Provider{}).initializeParams(ai.Request{Budget: api.Budget{RequestTimeout: "45s"}})
		Expect(err).NotTo(HaveOccurred())
		payload, err := json.Marshal(params)
		Expect(err).NotTo(HaveOccurred())
		var serialized map[string]any
		Expect(json.Unmarshal(payload, &serialized)).To(Succeed())
		Expect(serialized).To(HaveKeyWithValue("env", map[string]any{"API_TIMEOUT_MS": "45000"}))
	})

	It("hands it no env when none is declared", func() {
		params, err := (&Provider{}).initializeParams(ai.Request{})
		Expect(err).NotTo(HaveOccurred())
		payload, err := json.Marshal(params)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(payload)).NotTo(ContainSubstring(`"env"`))
	})

	It("starts Claude Code with the bridge's own environment and initialize's env on top (agent.ts query env)", func() {
		node, err := exec.LookPath("node")
		Expect(err).NotTo(HaveOccurred(), "node is required to run the bridge's tests")
		// go test runs in the package directory, beside query_env.ts.
		out, err := exec.Command(node, "--test", "query_env.test.ts").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(out))
	})
})
