package cli

import (
	"context"
	"io"
	"time"

	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type promptSteerer struct {
	interruptProviderStub
	input   string
	started chan struct{}
	release chan struct{}
	err     error
}

func (p *promptSteerer) Steer(_ context.Context, spec api.Spec) error {
	p.input = spec.Prompt.User
	if p.started != nil {
		close(p.started)
		<-p.release
	}
	return p.err
}

var _ = Describe("Explicit prompt delivery", func() {
	It("does not replay a promoted message after losing the steering reply", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		c.provider = &promptSteerer{err: io.ErrUnexpectedEOF}
		c.state.Status, c.state.TurnID = "running", "run:1"
		c.turnContext = ctx
		c.state.Capabilities = ChatCapabilities{FollowUp: true, Steer: true}
		_, err := c.send(ctx, ChatMessageRequest{Text: "Review", MessageID: "next", Delivery: "queue"})
		Expect(err).NotTo(HaveOccurred())
		_, err = c.send(ctx, ChatMessageRequest{MessageID: "next", Delivery: "steer", ExpectedTurnID: "run:1"})
		Expect(err).To(MatchError(io.ErrUnexpectedEOF))
		Expect(c.queue).To(BeEmpty())
	})
	It("queues once when the active turn ends before automatic steering", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		provider := &promptSteerer{err: api.ErrNoActiveTurn}
		c.provider = provider
		c.state.Status = "running"
		c.turnContext = ctx
		c.state.Capabilities = ChatCapabilities{FollowUp: true, Steer: true}
		req := ChatMessageRequest{Text: "Review", MessageID: "next"}
		response, err := c.send(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Status).To(Equal("queued"))
		provider.err = nil
		response, err = c.send(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Status).To(Equal("queued"))
		Expect(c.queue).To(HaveLen(1))
	})

	It("finishes an in-flight promotion before reporting discarded prompts", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		p := &promptSteerer{started: make(chan struct{}), release: make(chan struct{})}
		c.provider = p
		c.turnContext = ctx
		c.state.TurnID = "run:1"
		c.state.Status = "running"
		c.state.Capabilities = ChatCapabilities{Steer: true, FollowUp: true, Interrupt: true}
		for _, id := range []string{"promote", "discard"} {
			_, err := c.send(ctx, ChatMessageRequest{MessageID: id, Text: id, Delivery: "queue"})
			Expect(err).NotTo(HaveOccurred())
		}
		promoted := make(chan ChatMessageResponse, 1)
		go func() {
			defer GinkgoRecover()
			res, err := c.send(ctx, ChatMessageRequest{MessageID: "promote", Delivery: "steer", ExpectedTurnID: "run:1"})
			Expect(err).NotTo(HaveOccurred())
			promoted <- res
		}()
		Eventually(p.started).Should(BeClosed())
		stopped := make(chan ChatInterruptResponse, 1)
		go func() {
			defer GinkgoRecover()
			res, err := c.interrupt(ctx)
			Expect(err).NotTo(HaveOccurred())
			stopped <- res
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(Receive())
		close(p.release)
		Eventually(promoted).Should(Receive(HaveField("Status", "steered")))
		Eventually(stopped).Should(Receive(HaveField("DiscardedMessageIDs", []string{"discard"})))
	})
	It("keeps waiting after a cancelled or expired idle wake", func(ctx SpecContext) {
		c := newChatSession("run", PromptRenderResult{}, 0, newRunStream(), nil)
		c.state.Capabilities.FollowUp = true
		c.wake <- struct{}{}
		result := make(chan ChatQueuedMessage, 1)
		go func() {
			msg, err := c.waitForMessage(ctx, PromptRunSummary{})
			if err == nil {
				result <- msg
			}
			close(result)
		}()
		Eventually(c.wake).Should(BeEmpty())
		expired := time.Now().Add(-time.Minute)
		c.mu.Lock()
		c.queue = []ChatQueuedMessage{{MessageID: "expired", ExpiresAt: &expired}}
		c.mu.Unlock()
		c.wake <- struct{}{}
		Eventually(c.wake).Should(BeEmpty())
		_, err := c.send(ctx, ChatMessageRequest{MessageID: "next", Text: "Continue", Delivery: "queue"})
		Expect(err).NotTo(HaveOccurred())
		Eventually(result).Should(Receive(HaveField("MessageID", "next")))
	})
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
