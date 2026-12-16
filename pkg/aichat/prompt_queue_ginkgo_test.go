package aichat

import (
	"context"
	"time"

	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Prompt recovery", func() {
	It("matches a retry by submitted input and retains the first turn's presets", func(ctx SpecContext) {
		store := NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		q := NewService(ServiceOptions{}).prompts(store, thread.ID)
		input := messageInput{Message: chat.Message{MessageID: "next", Text: "Continue"}, Context: "initial"}
		input.ExpectedTurnID = "original"
		active := &activeTurn{id: input.ExpectedTurnID, steering: ctx, request: ChatRequest{Presets: []string{"review"}}}
		Expect(q.submit(ctx, store, thread.ID, active, input)).To(Succeed())
		Expect(q.submit(ctx, store, thread.ID, nil, input)).To(Succeed())
		input.Context = "different"
		Expect(q.submit(ctx, store, thread.ID, nil, input)).To(MatchError(database.ErrTurnRequestConflict))
		Expect(q.memory).To(HaveLen(1))
		req, err := queuedRequest(q.memory[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Presets).To(Equal([]string{"review"}))
	})

	It("cancels slow setup at expiry before a transcript write", func(ctx SpecContext) {
		store := NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		s := NewService(ServiceOptions{
			Threads: FixedThreadStore(store),
			Profile: RuntimeProfileProviderFunc(func(ctx context.Context, _ ...RuntimeProfileOption) (RuntimeProfile, error) {
				<-ctx.Done()
				return RuntimeProfile{}, ctx.Err()
			}),
		})
		q := s.prompts(store, thread.ID)
		expiry := time.Now().Add(100 * time.Millisecond)
		input := messageInput{Message: chat.Message{MessageID: "next", Text: "Continue", ExpiresAt: &expiry}}
		Expect(q.submit(ctx, store, thread.ID, nil, input)).To(Succeed())
		more, err := s.deliverNext(ctx, q)
		Expect(err).NotTo(HaveOccurred())
		Expect(more).To(BeTrue())
		Expect(q.memory[0].State).To(Equal(database.TurnRequestStateExpired))
		current, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(current.Messages).To(BeEmpty())
	}, SpecTimeout(3*time.Second))
})
