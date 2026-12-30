package aichat

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("chat admission", func() {
	It("uses the locked runtime of a queued thread", func() {
		var got api.Model
		handler := Admission{
			MaxBytes: 1024,
			RuntimeOf: func(_ context.Context, id string) (*api.RuntimeIdentity, error) {
				Expect(id).To(Equal("books"))
				return &api.RuntimeIdentity{Provider: "anthropic", Mode: api.ModeAgent, Model: "claude-sonnet-5-5"}, nil
			},
			Admit: func(ctx context.Context, r ChatRequest, m api.Model) (context.Context, error) {
				got = m
				return ctx, nil
			},
		}.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/chat/sessions/books/message", strings.NewReader(`{"text":"again"}`)))
		Expect(w.Code).To(Equal(204))
		Expect(got.Mode).To(Equal(api.ModeAgent))
		Expect(got.Name).To(Equal("claude-sonnet-5-5"))
	})
})
