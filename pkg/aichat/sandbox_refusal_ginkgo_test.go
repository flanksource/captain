package aichat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func sandboxedProfile(sandbox *api.SandboxRef) aichat.RuntimeProfile {
	return mustRuntimeProfile(api.SpecLayer{
		Name: "sandboxed", Scope: api.SpecLayerContext, Spec: api.Spec{Sandbox: sandbox},
	})
}

var _ = Describe("Chat sandboxes nothing applies to the turn", func() {
	var (
		store     aichat.ThreadStore
		thread    *aichat.Thread
		provider  *fakeStreamingProvider
		resolver  *fakeResolver
		authority *fakeExecutionAuthority
	)
	cli := &api.Model{Name: "openai/gpt-5.6-sol", Mode: api.ModeCLI}

	BeforeEach(func(ctx SpecContext) {
		store = aichat.NewMemoryThreadStore()
		var err error
		thread, err = store.Create(ctx, "Sandboxed")
		Expect(err).NotTo(HaveOccurred())
		provider = &fakeStreamingProvider{events: []api.Event{{Kind: api.EventResult, Success: true}}}
		resolver = &fakeResolver{provider: provider}
		authority = &fakeExecutionAuthority{execution: &fakeExecution{}}
	})

	handler := func(profile func() aichat.RuntimeProfile) http.Handler {
		return aichat.NewService(aichat.ServiceOptions{
			Resolver: resolver, Threads: aichat.FixedThreadStore(store), Authority: authority,
			Profile: aichat.RuntimeProfileProviderFunc(func(context.Context, ...aichat.RuntimeProfileOption) (aichat.RuntimeProfile, error) {
				return profile(), nil
			}),
		}).Handler()
	}
	send := func(h http.Handler) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		h.ServeHTTP(response, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
			ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Runtime: cli,
			Messages: []aichat.UIMessage{{ID: "user-1", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Edit the repo"}}}},
		}))
		return response
	}

	withSelection := func(sandbox *api.SandboxRef, selection *api.SandboxConfig) func() aichat.RuntimeProfile {
		return func() aichat.RuntimeProfile {
			profile := sandboxedProfile(sandbox)
			profile.ProviderConfig.SandboxSelection = selection
			return profile
		}
	}

	DescribeTable("refuses a new turn before admitting it or building a provider", func(ctx SpecContext, sandbox *api.SandboxRef, selection *api.SandboxConfig, reason string) {
		response := send(handler(withSelection(sandbox, selection)))

		Expect(resolver.configs).To(BeEmpty(), "no provider is built")
		Expect(authority.begins).To(BeEmpty(), "no execution is admitted")
		Expect(response.Code).To(Equal(http.StatusBadRequest), response.Body.String())
		Expect(response.Body.String()).To(ContainSubstring(reason))
		stored, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Messages).To(BeEmpty())
	},
		Entry("substrate", &api.SandboxRef{Mode: api.SandboxSubstrate}, nil, `sandbox "substrate"`),
		Entry("substrate on the provider config", nil, &api.SandboxConfig{Kind: api.SandboxSubstrate}, `sandbox "substrate"`),
		Entry("substrate with its selection", &api.SandboxRef{Mode: api.SandboxSubstrate}, &api.SandboxConfig{Kind: api.SandboxSubstrate}, `sandbox "substrate"`),
		Entry("git-agent", &api.SandboxRef{Mode: api.SandboxGitAgent}, nil, `sandbox "git-agent"`),
		Entry("docker", &api.SandboxRef{Mode: api.SandboxDocker}, nil, `sandbox "docker"`),
		Entry("docker selected off", &api.SandboxRef{Mode: api.SandboxDocker}, &api.SandboxConfig{Kind: api.SandboxOff}, `sandbox "docker"`),
		Entry("a docker backend other than the selected one", &api.SandboxRef{Mode: api.SandboxDocker, Backend: "pool"},
			&api.SandboxConfig{Kind: api.SandboxDocker, Name: "other"}, `sandbox "pool"`),
		// Spec resolution rejects a backend no mode was resolved for.
		Entry("a backend with no mode", &api.SandboxRef{Backend: "my-env"}, nil, "effective sandbox"),
	)

	DescribeTable("refuses to resume an approval whose persisted spec selects one", func(sandbox *api.SandboxRef, reason string) {
		authority.continuation = &aichat.ApprovalContinuation{
			Execution: authority.execution,
			Spec: api.Spec{
				Model:        api.Model{Name: "gpt-5.6-sol", Mode: api.ModeCLI},
				Sandbox:      sandbox,
				ToolApproval: &api.ToolApprovalResume{},
			},
		}
		h := handler(func() aichat.RuntimeProfile { return sandboxedProfile(nil) })

		response := httptest.NewRecorder()
		h.ServeHTTP(response, requestJSON(http.MethodPost,
			"/api/chat/sessions/"+thread.ID+"/approvals/0e5dc2fe-8b77-44e9-a3de-6a00298c8bde", map[string]any{"approved": true}))

		Expect(resolver.configs).To(BeEmpty())
		Expect(response.Body.String()).To(ContainSubstring(reason))
		Expect(authority.execution.closed).To(BeTrue())
	},
		Entry("substrate", &api.SandboxRef{Mode: api.SandboxSubstrate}, `sandbox "substrate"`),
		Entry("docker", &api.SandboxRef{Mode: api.SandboxDocker}, `sandbox "docker"`),
		Entry("a backend with no mode", &api.SandboxRef{Backend: "my-env"}, `sandbox "my-env"`),
	)

	DescribeTable("refuses a queued prompt drained after the profile selects one", func(ctx SpecContext, sandbox *api.SandboxRef, reason string) {
		var sandboxed atomic.Bool
		h := handler(func() aichat.RuntimeProfile {
			if sandboxed.Load() {
				return sandboxedProfile(sandbox)
			}
			return sandboxedProfile(nil)
		})
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) {
			sandboxed.Store(true)
			events := make(chan api.Event, 1)
			events <- api.Event{Kind: api.EventResult, Success: true}
			close(events)
			return events, nil
		}
		path := "/api/chat/sessions/" + thread.ID
		Expect(store.SetRuntime(ctx, thread.ID, api.Model{Name: "gpt-5.6-sol", Provider: api.OpenAI, Mode: api.ModeCLI})).To(Succeed())
		queued := httptest.NewRecorder()
		h.ServeHTTP(queued, requestJSON(http.MethodPost, path+"/message", map[string]string{"messageId": "next", "text": "next"}))
		Expect(queued.Code).To(Equal(http.StatusAccepted), queued.Body.String())

		Expect(send(h).Code).To(Equal(http.StatusOK))

		Eventually(func() string {
			state := httptest.NewRecorder()
			h.ServeHTTP(state, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
			return state.Body.String()
		}).Should(And(ContainSubstring(`"status":"idle"`), ContainSubstring(reason)))
		Expect(resolver.configs).To(HaveLen(1), "only the first, unsandboxed turn built a provider")
	},
		Entry("substrate", &api.SandboxRef{Mode: api.SandboxSubstrate}, `sandbox \"substrate\"`),
		Entry("docker", &api.SandboxRef{Mode: api.SandboxDocker}, `sandbox \"docker\"`),
		Entry("a backend with no mode", &api.SandboxRef{Backend: "my-env"}, "effective sandbox"),
	)

	DescribeTable("still runs the sandboxes chat applies itself", func(sandbox *api.SandboxRef, selection *api.SandboxConfig) {
		response := send(handler(withSelection(sandbox, selection)))

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(provider.specs).To(HaveLen(1))
		Expect(provider.specs[0].Sandbox).To(Equal(sandbox))
		Expect(resolver.configs[0].SandboxSelection).To(Equal(selection))
	},
		Entry("none", nil, nil),
		Entry("off", &api.SandboxRef{Mode: api.SandboxOff}, nil),
		Entry("off, inside a substrate environment", &api.SandboxRef{Mode: api.SandboxOff, Within: api.SandboxSubstrate}, nil),
		Entry("native", &api.SandboxRef{Mode: api.SandboxNative}, nil),
		Entry("docker the provider config selects", &api.SandboxRef{Mode: api.SandboxDocker, Backend: "pool"}, &api.SandboxConfig{Kind: api.SandboxDocker, Name: "pool"}),
		Entry("docker only the provider config selects", nil, &api.SandboxConfig{Kind: api.SandboxDocker}),
	)
})

var _ = Describe("Chat turns that fail after spending", func() {
	It("reports and accrues the usage and cost the failure carries", func(ctx SpecContext) {
		store := aichat.NewMemoryThreadStore()
		thread, err := store.Create(ctx, "Capped")
		Expect(err).NotTo(HaveOccurred())
		provider := &fakeStreamingProvider{events: []api.Event{{
			Kind: api.EventError, Error: "budget exceeded: spent $0.2500 of $0.2000 budget",
			Usage: &api.Usage{InputTokens: 20, OutputTokens: 5}, CostUSD: 0.25,
		}}}
		response := httptest.NewRecorder()
		aichat.NewService(aichat.ServiceOptions{
			Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store),
		}).Handler().ServeHTTP(response, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
			ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Runtime: &api.Model{Name: "gemini", Mode: api.ModeAPI},
			Messages: []aichat.UIMessage{{ID: "user-1", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Go"}}}},
		}))

		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		Expect(response.Body.String()).To(ContainSubstring("budget exceeded"))
		parts := decodedDataLines(response.Body.String())
		Expect(parts[len(parts)-1]).To(HaveKeyWithValue("messageMetadata", And(
			HaveKeyWithValue("cost", 0.25), HaveKeyWithValue("threadCostUsd", 0.25),
			HaveKeyWithValue("usage", HaveKeyWithValue("inputTokens", BeEquivalentTo(20))),
		)))
		stored, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.TotalCostUSD).To(Equal(0.25))
		Expect(stored.TotalInputTokens).To(Equal(20))
		Expect(stored.Messages[1].Metadata.Cost).To(Equal(0.25))
	})
})
