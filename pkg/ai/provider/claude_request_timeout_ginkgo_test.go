// Specs for how claude-cli applies budget.requestTimeout: as Claude Code's API_TIMEOUT_MS, set
// through the settings document the CLI is started with, which reaches it inside any sandbox.
package provider

import (
	"encoding/json"
	"os"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("claude-cli budget.requestTimeout", func() {
	settingsOf := func(req ai.Request) map[string]any {
		GinkgoHelper()
		args, cleanup, err := buildClaudeCLIArgs("claude-sonnet-5", req)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(cleanup)
		path := sandboxFlagValue(args, "--settings")
		if path == "" {
			return nil
		}
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		var settings map[string]any
		Expect(json.Unmarshal(data, &settings)).To(Succeed())
		return settings
	}

	It("sets API_TIMEOUT_MS in the settings' env", func() {
		settings := settingsOf(ai.Request{Prompt: api.Prompt{User: "fix"}, Budget: api.Budget{RequestTimeout: "90s"}})
		Expect(settings).To(HaveKeyWithValue("env", map[string]any{"API_TIMEOUT_MS": "90000"}))
	})

	It("leaves Claude Code's own request timeout alone when none is declared", func() {
		Expect(settingsOf(ai.Request{Prompt: api.Prompt{User: "fix"}})).NotTo(HaveKey("env"))
	})
})
