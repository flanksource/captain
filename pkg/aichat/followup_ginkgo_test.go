package aichat_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type resultDisconnect struct{ *httptest.ResponseRecorder }

func (w resultDisconnect) Write(data []byte) (int, error) {
	if bytes.Contains(data, []byte("data-result")) {
		return 0, errors.New("client disconnected")
	}
	return w.ResponseRecorder.Write(data)
}

type steeringChatProvider struct {
	*fakeStreamingProvider
	received chan string
}

func (p *steeringChatProvider) Steer(ctx context.Context, spec api.Spec) error {
	p.received <- spec.Prompt.User
	switch spec.Prompt.User {
	case "unconfirmed":
		return io.ErrUnexpectedEOF
	case "between":
		return api.ErrNoActiveTurn
	}
	if spec.Prompt.User == "late" {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

var _ = Describe("Session prompt delivery", func() {
	It("keeps an unacknowledged attempt out of later drains", func(ctx SpecContext) {
		store := aichat.NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Receipt")
		Expect(err).NotTo(HaveOccurred())
		Expect(store.SetRuntime(ctx, thread.ID, api.Model{Name: "test-model", Provider: api.OpenAI, Mode: api.ModeAPI})).To(Succeed())
		path := "/api/chat/sessions/" + thread.ID
		provider := &fakeStreamingProvider{}
		handler := aichat.NewService(aichat.ServiceOptions{Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store)}).Handler()
		state := func() string {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
			return out.Body.String()
		}
		atDispatch := make(chan string, 1)
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) {
			ch := make(chan api.Event, 1)
			if len(provider.specs) == 2 {
				atDispatch <- state()
				ch <- api.Event{Kind: api.EventInterrupted, Reason: "user"}
			} else {
				ch <- api.Event{Kind: api.EventResult, Success: true, Model: "test-model"}
			}
			close(ch)
			return ch, nil
		}
		for _, id := range []string{"unknown", "next"} {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, requestJSON(http.MethodPost, path+"/message", map[string]string{"messageId": id, "text": id}))
			Expect(out.Code).To(Equal(202))
		}
		for _, id := range []string{"start", "resume"} {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
				ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Runtime: &api.Model{Name: "openai/test-model", Mode: api.ModeAPI},
				Messages: []aichat.UIMessage{{ID: id, Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: id}}}},
			}))
			Expect(out.Code).To(Equal(200), out.Body.String())
			Eventually(state).Should(ContainSubstring(`"status":"idle"`))
			Expect(state()).To(ContainSubstring(`"unresolved":["unknown"]`))
		}
		Expect(atDispatch).To(Receive(ContainSubstring(`"unresolved":["unknown"]`)))
		current, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(current.Messages).To(HaveLen(6))
		Expect(current.Messages[4].ID).To(Equal("next"))
		Expect(provider.specs).To(HaveLen(4))
	})

	It("steers once without interrupting and drains remaining prompts in order after a disconnect", func(ctx SpecContext) {
		store := aichat.NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		started := make(chan chan api.Event, 4)
		provider := &steeringChatProvider{&fakeStreamingProvider{}, make(chan string, 8)}
		provider.interrupt = func(context.Context) error { return errors.New("interrupt rejected") }
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) {
			ch := make(chan api.Event, 1)
			started <- ch
			return ch, nil
		}
		handler := aichat.NewService(aichat.ServiceOptions{Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store)}).Handler()
		req := requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Model: "openai/test-model", Messages: []aichat.UIMessage{{ID: "initial", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Inspect"}}}}})
		client, disconnect := context.WithCancel(ctx)
		defer disconnect()
		go handler.ServeHTTP(resultDisconnect{httptest.NewRecorder()}, req.WithContext(client))
		var events chan api.Event
		Eventually(started).Should(Receive(&events))
		defer func() {
			if events != nil {
				close(events)
			}
		}()
		send := func(id, delivery, turn string) int {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, requestJSON(http.MethodPost, "/api/chat/sessions/"+thread.ID+"/message", map[string]string{"messageId": id, "text": id, "delivery": delivery, "expectedTurnId": turn}))
			return out.Code
		}
		Eventually(func() string {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/chat/sessions/"+thread.ID+"/chat", nil))
			return out.Body.String()
		}).Should(ContainSubstring(`"steer":true`))
		Expect(send("stale", "", "previous")).To(Equal(202))
		Expect(send("stale", "cancel", "")).To(Equal(202))
		Expect(send("unconfirmed", "", "")).To(Equal(http.StatusBadGateway))
		Expect(provider.received).To(Receive(Equal("unconfirmed")))
		Expect(send("unconfirmed", "cancel", "")).To(Equal(409))
		Expect(send("automatic", "", "initial")).To(Equal(202))
		Expect(provider.received).To(Receive(Equal("automatic")))
		Expect(send("automatic", "", "initial")).To(Equal(409))
		Expect(send("between", "", "initial")).To(Equal(202))
		Expect(provider.received).To(Receive(Equal("between")))
		Expect(send("between", "cancel", "")).To(Equal(202))
		for _, id := range []string{"change", "first", "first", "remove", "second"} {
			Expect(send(id, "queue", "")).To(Equal(202))
		}
		Expect(send("remove", "cancel", "")).To(Equal(202))
		for _, id := range []string{"after-interrupt", "after-retry"} {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/api/chat/sessions/"+thread.ID+"/interrupt", nil))
			Expect(out.Code).To(Equal(http.StatusBadGateway))
			Expect(send(id, "queue", "initial")).To(Equal(202))
			Expect(send(id, "cancel", "")).To(Equal(202))
		}
		Expect(send("change", "steer", "stale")).To(Equal(409))
		Expect(send("change", "steer", "initial")).To(Equal(202))
		Expect(provider.received).To(Receive(Equal("change")))
		Expect(started).To(BeEmpty())
		Expect(send("late", "queue", "initial")).To(Equal(202))
		steered := make(chan int, 1)
		go func() { steered <- send("late", "steer", "initial") }()
		Eventually(provider.received).Should(Receive(Equal("late")))
		Expect(send("remove-while-steering", "queue", "initial")).To(Equal(202))
		Expect(send("remove-while-steering", "cancel", "")).To(Equal(202))
		disconnect()
		for _, id := range []string{"first", "second", ""} {
			events <- api.Event{Kind: api.EventResult, Success: true, Model: "test-model"}
			close(events)
			events = nil
			if id == "first" {
				Eventually(steered).Should(Receive(Equal(http.StatusConflict)))
			}
			if id != "" {
				Eventually(started).Should(Receive(&events))
			}
		}
		Eventually(func() []string {
			stored, e := store.Get(ctx, thread.ID)
			Expect(e).NotTo(HaveOccurred())
			var ids []string
			for _, m := range stored.Messages {
				if m.Role == "user" {
					ids = append(ids, m.ID)
				}
			}
			return ids
		}).Should(Equal([]string{"initial", "automatic", "change", "first", "second"}))
	})
})
