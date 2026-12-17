// Specs for how the Jev provider applies budget.requestTimeout: as the bound on one request to
// its API, in place of its own 30s.
package jev

import (
	"context"
	"encoding/json"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Jev budget.requestTimeout", func() {
	It("gives up a request that hasn't been answered within it", func(ctx SpecContext) {
		proxy, err := aimock.StallFirstRequest("http://127.0.0.1:9")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(proxy.Close)
		provider, err := newConvertedProvider(ai.Config{
			Model: api.Model{Name: "jev-latest"}, APIKey: "test-key", APIURL: proxy.URL(),
			Budget: api.Budget{RequestTimeout: "200ms"},
		})
		Expect(err).NotTo(HaveOccurred())

		runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err = provider.Execute(runCtx, ai.Request{Prompt: api.Prompt{
			User: "Route this.", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"route":{"type":"string","enum":["billing","technical"]}},"required":["route"],"additionalProperties":false}`),
		}})
		Expect(err).To(MatchError(ContainSubstring("Client.Timeout exceeded")))
		Expect(proxy.Requests()).To(Equal(1))
	})

	It("refuses a request timeout that can't bound a request", func() {
		_, err := New(ai.Config{
			Model: api.Model{Name: "jev-latest"}, APIKey: "test-key", Budget: api.Budget{RequestTimeout: "-1s"},
		})
		Expect(err).To(MatchError(ContainSubstring(`invalid budget requestTimeout "-1s"`)))
	})
})
