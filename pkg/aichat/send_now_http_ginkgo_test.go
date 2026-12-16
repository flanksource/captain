package aichat_test

import (
	"context"
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Send now HTTP retry", func() {
	It("retains the abandonment marker across repeated regeneration", func(ctx SpecContext) {
		store := aichat.NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		Expect(store.AppendMessage(ctx, thread.ID, aichat.UIMessage{ID: "old", Role: "assistant", Parts: []aichat.UIPart{
			{Type: "dynamic-tool", ToolName: "SessionTitle", ToolCallID: "call_old", State: "input-available"},
		}})).To(Succeed())
		provider := &fakeStreamingProvider{events: []api.Event{{Kind: api.EventText, Text: "continued"}, {Kind: api.EventResult, Success: true, Model: "test-model"}}}
		handler := aichat.NewService(aichat.ServiceOptions{Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store)}).Handler()
		req := aichat.ChatRequest{ID: thread.ID, ThreadID: thread.ID, Model: "openai/test-model", Trigger: "submit-message", SendNow: true,
			Messages: []aichat.UIMessage{{ID: "follow-up", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Continue"}}}}}
		for range 3 {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, requestJSON(http.MethodPost, "/api/chat", req))
			Expect(out.Code).To(Equal(200), out.Body.String())
			current, err := store.Get(ctx, thread.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(current.Messages).To(HaveLen(3))
			Expect(current.Messages[2].Parts).To(ContainElement(HaveField("Type", "data-abandoned-tools")))
			req.Trigger, req.SendNow, req.MessageID, req.Messages = "regenerate-message", false, current.Messages[2].ID, current.Messages
		}
	})

	It("admits the original user message once without rewriting a stale tool call", func(ctx SpecContext) {
		store := aichat.NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		old := aichat.UIMessage{ID: "previous", Role: "assistant", Parts: []aichat.UIPart{
			{Type: "dynamic-tool", ToolName: "SessionTitle", ToolCallID: "call_old", State: "input-available"},
		}}
		Expect(store.AppendMessage(ctx, thread.ID, old)).To(Succeed())
		provider := &fakeStreamingProvider{events: []api.Event{
			{Kind: api.EventText, Text: "continued"},
			{Kind: api.EventResult, Success: true, SessionID: "session-1", Model: "test-model"},
		}}
		handler := aichat.NewService(aichat.ServiceOptions{
			Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store),
		}).Handler()
		send := func(override bool) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
				ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Model: "openai/test-model", SendNow: override,
				Messages: []aichat.UIMessage{{ID: "follow-up", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Continue"}}}},
			}))
			return response
		}
		blocked := send(false)
		Expect(blocked.Code).To(Equal(http.StatusBadRequest))
		Expect(blocked.Body.String()).To(ContainSubstring(`message 1 part 1: tool call "call_old" is not terminal (state "input-available")`))
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) {
			if len(provider.specs) == 1 {
				queued := httptest.NewRecorder()
				handler.ServeHTTP(queued, requestJSON(http.MethodPost, "/api/chat/sessions/"+thread.ID+"/message", map[string]string{"messageId": "later", "text": "Review", "delivery": "queue"}))
				Expect(queued.Code).To(Equal(202))
			}
			ch := make(chan api.Event, len(provider.events))
			for _, event := range provider.events {
				ch <- event
			}
			close(ch)
			return ch, nil
		}
		retried := send(true)
		Expect(retried.Code).To(Equal(http.StatusOK), retried.Body.String())
		stored, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Eventually(func() []aichat.UIMessage {
			stored, err = store.Get(ctx, thread.ID)
			Expect(err).NotTo(HaveOccurred())
			return stored.Messages
		}).Should(HaveLen(5))
		Expect(stored.Messages[3].ID).To(Equal("later"))
		Expect(stored.Messages[0]).To(Equal(old))
		Expect(stored.Messages[1].ID).To(Equal("follow-up"))
	})
})
