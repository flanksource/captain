// Specs for how captain's OpenAI API mode applies budget.requestTimeout: a request whose response
// hasn't started within it is given up, and the SDK retries it.
package openai

import (
	"context"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/aimock/openaimock"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("OpenAI budget.requestTimeout", func() {
	It("gives up a request that never starts answering, and the retry answers", func(ctx SpecContext) {
		scenario, err := aimock.Parse([]byte(`openai:
  - respond: {text: answered on the retry}
`))
		Expect(err).NotTo(HaveOccurred())
		server, err := openaimock.Start(openaimock.Options{Scenario: scenario})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(server.Close)
		proxy, err := aimock.StallFirstRequest(server.URL())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(proxy.Close)

		provider, err := New(ai.Config{
			Model:  api.Model{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeAPI},
			APIKey: aimock.DummyKey, APIURL: openaimock.APIURL(proxy.URL()),
			Budget: api.Budget{RequestTimeout: "300ms"},
		})
		Expect(err).NotTo(HaveOccurred())

		runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		response, err := provider.Execute(runCtx, ai.Request{Prompt: api.Prompt{User: "Answer."}})
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Text).To(Equal("answered on the retry"))
		Expect(proxy.Requests()).To(Equal(2))
	})

	It("refuses a request timeout that can't bound a request", func() {
		_, err := New(ai.Config{
			Model:  api.Model{Name: "gpt-5", Provider: api.OpenAI, Mode: api.ModeAPI},
			APIKey: aimock.DummyKey, Budget: api.Budget{RequestTimeout: "soon"},
		})
		Expect(err).To(MatchError(ContainSubstring(`invalid budget requestTimeout "soon"`)))
	})
})
