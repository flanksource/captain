package cli

import (
	"github.com/flanksource/captain/pkg/session"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	"github.com/flanksource/clicky/cache/collection"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"net/http/httptest"
	"strings"
	"time"
)

var _ = Describe("Session projections", func() {
	It("stops automatic refresh for terminal metadata and slows inactive views", func() {
		view := sessioncache.View{Detail: &session.Session{LifecycleStatus: "failed"}, FreshFor: time.Second}
		state := collection.RefreshContext{Now: time.Now()}
		Expect(view.RefreshAfter(state)).To(BeZero())
		view.Detail.LifecycleStatus = "running"
		state.LastAccessedAt = state.Now
		Expect(view.RefreshAfter(state)).To(Equal(time.Second))
		state.Now = state.Now.Add(time.Hour)
		Expect(view.RefreshAfter(state)).To(BeNumerically(">", time.Second))
	})
	It("accepts thread windows on the canonical route", func() {
		opts, err := sessionWindowFromQuery("session", httptest.NewRequest("GET", "/api/v1/sessions/session?view=thread&tail=20", nil))
		Expect(err).NotTo(HaveOccurred())
		Expect(opts.Tail).To(Equal(20))
	})
	It("keeps full text outside summary and picker payloads", func() {
		row := SessionRecord{Key: "root", InitialPrompt: strings.Repeat("界", 201), CWD: "private"}
		summary := projectSession(row, "summary")
		Expect(summary.PromptPreview).To(Equal(strings.Repeat("界", 160)))
		Expect(summary.InitialPrompt).To(BeEmpty())
		Expect(projectSession(row, "picker").CWD).To(BeEmpty())
		Expect(row.InitialPrompt).To(HaveLen(603))
	})
})
