// Specs for how a cmux Claude run applies budget.requestTimeout: as Claude Code's API_TIMEOUT_MS
// in the environment its terminal starts it with.
package cmux

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
)

var _ = Describe("cmux agent environment under budget.requestTimeout", func() {
	It("starts claude with API_TIMEOUT_MS", func() {
		env, err := agentEnv("claude", ai.Request{Budget: api.Budget{RequestTimeout: "2m"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(env).To(HaveKeyWithValue("API_TIMEOUT_MS", "120000"))
	})

	It("leaves codex, which takes no per-request timeout, and an undeclared timeout alone", func() {
		env, err := agentEnv("codex", ai.Request{Budget: api.Budget{RequestTimeout: "2m"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(env).NotTo(HaveKey("API_TIMEOUT_MS"))
		env, err = agentEnv("claude", ai.Request{})
		Expect(err).NotTo(HaveOccurred())
		Expect(env).NotTo(HaveKey("API_TIMEOUT_MS"))
	})
})
