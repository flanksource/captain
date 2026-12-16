package aichat

import (
	"context"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Prompt recovery", func() {
	It("does not accept an interrupted stream without provider output", func(ctx SpecContext) {
		events := make(chan api.Event, 1)
		events <- api.Event{Kind: api.EventInterrupted, Reason: "user"}
		close(events)
		accepted := false
		options := persistedEventOptions{Request: ChatRequest{ThreadID: "thread", Messages: []UIMessage{{ID: "input", Role: "user"}}},
			active: &activeTurn{}, onAccepted: func(UIMessage) error { accepted = true; return nil }}
		for event := range NewService(ServiceOptions{}).persistedEvents(ctx, options, events) {
			Expect(event.Kind).To(Equal(api.EventInterrupted))
		}
		Expect(accepted).To(BeFalse())
	})

	It("rejects incomplete file references before they can block delivery", func(ctx SpecContext) {
		store := NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Files")
		Expect(err).NotTo(HaveOccurred())
		q := NewService(ServiceOptions{}).prompts(store, thread.ID)
		for _, url := range []string{"", "/api/attachments/", "https://example.org/file", "data:text/plain;base64,!"} {
			input := messageInput{Message: chat.Message{MessageID: "invalid"}, Files: []UIPart{{Type: "file", URL: url}}}
			Expect(q.submit(ctx, store, thread.ID, nil, input)).To(HaveOccurred())
		}
		Expect(q.memory).To(BeEmpty())
		input := messageInput{Message: chat.Message{MessageID: "valid"}, Files: []UIPart{
			{Type: "file", AttachmentID: "uploaded"}, {Type: "file", URL: "/api/attachments/another"}, {Type: "file", URL: "data:text/plain;base64,SGk="},
		}}
		Expect(q.submit(ctx, store, thread.ID, nil, input)).To(Succeed())
	})

	It("keeps the original expiry after releasing a steering claim", func(ctx SpecContext) {
		store := NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Retry")
		Expect(err).NotTo(HaveOccurred())
		q := NewService(ServiceOptions{}).prompts(store, thread.ID)
		until := time.Now().Add(30 * time.Minute)
		input := messageInput{Message: chat.Message{MessageID: "retry", Text: "Review", ExpiresAt: &until}}
		Expect(q.submit(ctx, store, thread.ID, nil, input)).To(Succeed())
		row, _, err := q.claim(ctx, "retry", &activeTurn{})
		Expect(err).NotTo(HaveOccurred())
		Expect(q.release(ctx, &row)).To(Succeed())
		Expect(*q.memory[0].ExpiresAt).To(Equal(until))
	})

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
		q.mu.Lock()
		more, err := s.deliverNext(ctx, q)
		q.mu.Unlock()
		Expect(err).NotTo(HaveOccurred())
		Expect(more).To(BeTrue())
		Expect(q.memory[0].State).To(Equal(database.TurnRequestStateExpired))
		current, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(current.Messages).To(BeEmpty())
	}, SpecTimeout(3*time.Second))
})
