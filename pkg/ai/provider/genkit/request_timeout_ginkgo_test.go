// Specs for how captain's genkit API mode applies budget.requestTimeout: a request whose response
// hasn't started within it is given up, and the provider's SDK retries it.
package genkit

import (
	"context"
	"time"

	"github.com/firebase/genkit/go/plugins/googlegenai"
	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/aimock/anthropicmock"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("genkit budget.requestTimeout", func() {
	It("gives up an Anthropic request that never starts answering, and the retry answers", func(ctx SpecContext) {
		scenario, err := aimock.Parse([]byte(`anthropic:
  - respond: {text: answered on the retry}
`))
		Expect(err).NotTo(HaveOccurred())
		server, err := anthropicmock.Start(anthropicmock.Options{Scenario: scenario})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(server.Close)
		proxy, err := aimock.StallFirstRequest(server.URL())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(proxy.Close)

		provider, err := New(ai.Config{
			Model:  api.Model{Name: bufferedAnthropicModel, Provider: ai.Anthropic, Mode: api.ModeAPI},
			APIKey: aimock.DummyKey, APIURL: proxy.URL(),
			Budget: api.Budget{RequestTimeout: "300ms"},
		})
		Expect(err).NotTo(HaveOccurred())

		runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		response, err := provider.Execute(runCtx, bufferedAnthropicRequest(api.Prompt{User: "Answer."}))
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Text).To(Equal("answered on the retry"))
		Expect(proxy.Requests()).To(Equal(2))
	})

	It("refuses a request timeout that can't bound a request", func() {
		_, err := New(ai.Config{
			Model:  api.Model{Name: bufferedAnthropicModel, Provider: ai.Anthropic, Mode: api.ModeAPI},
			APIKey: aimock.DummyKey, Budget: api.Budget{RequestTimeout: "0s"},
		})
		Expect(err).To(MatchError(ContainSubstring(`invalid budget requestTimeout "0s"`)))
	})

	It("keeps an instance per request timeout, since the plugin's client carries it", func() {
		Expect(instanceKey{provider: ai.Anthropic.Name, apiKey: "k", requestTimeout: time.Minute}).
			NotTo(Equal(instanceKey{provider: ai.Anthropic.Name, apiKey: "k"}))
	})

	It("sends Gemini's requests with a client that gives up a response that hasn't started", func() {
		plugin, err := pluginFor(ai.Google, "k", "", 90*time.Second)
		Expect(err).NotTo(HaveOccurred())
		gemini, ok := plugin.(*googlegenai.GoogleAI)
		Expect(ok).To(BeTrue())
		Expect(gemini.HTTPClient).NotTo(BeNil())
		Expect(gemini.HTTPClient.Transport).To(HaveField("ResponseHeaderTimeout", 90*time.Second))

		plugin, err = pluginFor(ai.Google, "k", "", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(plugin.(*googlegenai.GoogleAI).HTTPClient).To(BeNil())
	})
})
