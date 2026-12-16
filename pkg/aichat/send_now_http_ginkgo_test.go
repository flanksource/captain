package aichat_test

import (
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Send now HTTP retry", func() {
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
		retried := send(true)
		Expect(retried.Code).To(Equal(http.StatusOK), retried.Body.String())
		stored, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Messages).To(HaveLen(3))
		Expect(stored.Messages[0]).To(Equal(old))
		Expect(stored.Messages[1].ID).To(Equal("follow-up"))
	})
})
