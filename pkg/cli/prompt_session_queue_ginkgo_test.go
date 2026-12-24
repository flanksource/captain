package cli

import (
	"context"

	"github.com/flanksource/captain/pkg/ai"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("shared session admission", func() {
	It("joins an explicit resume and later grouped comments to the same conversation", func() {
		queue := sessionRunQueue{tails: map[string]*promptConversation{}}
		launch := promptLaunch{SessionKey: "shared", Rendered: PromptRenderResult{Provider: "anthropic", Mode: "agent"}}
		first, second, third := newRunStream(), newRunStream(), newRunStream()
		Expect(queue.enqueue(launch, first)).To(BeNil())
		queue.observeSession(first, launch.Rendered, ai.Event{SessionID: "provider-session"})
		resume := launch
		resume.SessionKey, resume.Rendered.Input.SessionID = "", "provider-session"
		Expect(queue.enqueue(resume, second)).To(BeIdenticalTo(first))
		Expect(queue.enqueue(launch, third)).To(BeIdenticalTo(second))
	})

	It("keeps the conversation when a queued turn is cancelled before it starts", func() {
		first, cancelled := newRunStream(), newRunStream()
		cancelled.previous = first
		cancelled.fail("stopped")
		first.complete(PromptRunSummary{Success: true, SessionID: "provider-session"})
		rendered := PromptRenderResult{}
		Expect(continuePromptSession(context.Background(), cancelled, &rendered)).To(Succeed())
		Expect(rendered.Input.SessionID).To(Equal("provider-session"))
		Expect(rendered.Config.SessionID).To(Equal("provider-session"))
	})

	It("starts the conversation itself when no earlier turn reached the provider, without resuming a Captain admission identity", func() {
		first := newRunStream()
		first.setRun(PromptRunFrame{SessionID: "captain-admission"})
		first.fail("admission refused")
		rendered := PromptRenderResult{}
		Expect(continuePromptSession(context.Background(), first, &rendered)).To(Succeed())
		Expect(rendered.Input.SessionID).To(BeEmpty())
	})

	It("keeps an explicit resume when no earlier turn reached the provider", func() {
		first := newRunStream()
		first.fail("admission refused")
		rendered := PromptRenderResult{}
		rendered.Input.SessionID, rendered.Config.SessionID = "provider-session", "provider-session"
		Expect(continuePromptSession(context.Background(), first, &rendered)).To(Succeed())
		Expect([]string{rendered.Input.SessionID, rendered.Config.SessionID}).To(Equal([]string{"provider-session", "provider-session"}))
	})

	It("cancels a queued turn without waiting for the active turn", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rendered := PromptRenderResult{}
		Expect(continuePromptSession(ctx, newRunStream(), &rendered)).To(MatchError(context.Canceled))
	})
})
