package cli

import (
	"context"

	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type promptSteerer struct {
	interruptProviderStub
	input string
}

func (p *promptSteerer) Steer(_ context.Context, spec api.Spec) error {
	p.input = spec.Prompt.User
	return nil
}

var _ = Describe("Explicit prompt delivery", func() {
	It("promotes a queued prompt by id into the same running turn", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		provider := &promptSteerer{}
		c.provider = provider
		c.state.Status = "running"
		c.state.Turn = 1
		c.state.TurnID = "run:1"
		c.turnContext = ctx
		c.state.Capabilities = ChatCapabilities{FollowUp: true, Steer: true}
		req := ChatMessageRequest{Text: "Check tests", MessageID: "next", Delivery: "queue"}
		for range 2 {
			response, err := c.send(ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Status).To(Equal("queued"))
		}
		Expect(c.queue).To(HaveLen(1))
		Expect(provider.input).To(BeEmpty())
		response, err := c.send(ctx, ChatMessageRequest{Delivery: "steer", MessageID: "next", ExpectedTurnID: "run:1"})
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Status).To(Equal("steered"))
		Expect(c.queue).To(BeEmpty())
		Expect(provider.input).To(Equal("Check tests"))
		Expect(provider.interrupted).To(BeFalse())
	})
	It("cancels a promotion after the provider has ended the turn", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		provider := &promptSteerer{}
		c.provider = provider
		c.state.Status = "running"
		c.state.Turn = 1
		c.state.TurnID = "run:1"
		c.state.Capabilities = ChatCapabilities{FollowUp: true, Steer: true}
		turn, cancel := context.WithCancel(ctx)
		c.turnContext = turn
		_, err := c.send(ctx, ChatMessageRequest{Text: "Review", MessageID: "later", Delivery: "queue"})
		Expect(err).NotTo(HaveOccurred())
		cancel()
		_, err = c.send(ctx, ChatMessageRequest{Delivery: "steer", MessageID: "later", ExpectedTurnID: "run:1"})
		Expect(err).To(HaveOccurred())
		Expect(provider.input).To(BeEmpty())
		Expect(c.queue).To(BeEmpty())
	})
})
