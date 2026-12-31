package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/approval"
	aitools "github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/runclock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a run's approvals", func() {
	type answer struct {
		decision api.ApprovalDecision
		err      error
	}
	agent := PromptRenderResult{Provider: "anthropic", Mode: "agent"}
	request := api.ApprovalRequest{
		Tool: "Bash", ToolUseID: "toolu_1", Kind: api.ApprovalKindCommand,
		Input: map[string]any{"command": "make test"}, Command: &api.CommandApproval{Command: "make test"},
	}

	var (
		broker *runBroker
		stream *runStream
		server *httptest.Server
	)
	BeforeEach(func() {
		broker = &runBroker{runs: map[string]*runStream{}}
		broker.enableApprovals()
		stream = broker.create("run-1")
		mux := http.NewServeMux()
		mux.Handle("POST /{runId}/approvals/{approvalId}", handlePromptRunApproval(broker))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	ask := func(ctx context.Context) chan answer {
		answers := make(chan answer, 1)
		onApproval := stream.approvalFunc(agent)
		go func() {
			decision, err := onApproval(ctx, request)
			answers <- answer{decision, err}
		}()
		return answers
	}
	pending := func() []RunApproval {
		snapshot, ch := stream.subscribeEvents()
		stream.unsubscribeEvents(ch)
		return snapshot.Approvals
	}
	post := func(id, body string) (int, string) {
		GinkgoHelper()
		resp, err := http.Post(server.URL+"/run-1/approvals/"+id, "application/json", strings.NewReader(body))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		text, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, string(text)
	}

	It("holds the tool until the page answers, once", func() {
		answers := ask(context.Background())
		Eventually(pending).Should(HaveLen(1))
		shown := pending()[0]
		Expect(shown.Request.Command.Command).To(Equal("make test"))
		Consistently(answers, "50ms").ShouldNot(Receive())

		status, _ := post(shown.ID, `{"approved":true}`)
		Expect(status).To(Equal(http.StatusAccepted))
		var got answer
		Eventually(answers).Should(Receive(&got))
		Expect(got).To(Equal(answer{decision: api.ApprovalDecision{Allow: true}}))
		Expect(pending()).To(BeEmpty())

		status, _ = post(shown.ID, `{"approved":false}`)
		Expect(status).To(Equal(http.StatusConflict))
	})

	It("passes a denial's reason to the agent", func() {
		answers := ask(context.Background())
		Eventually(pending).Should(HaveLen(1))
		status, _ := post(pending()[0].ID, `{"approved":false,"reason":"use make lint"}`)
		Expect(status).To(Equal(http.StatusAccepted))
		var got answer
		Eventually(answers).Should(Receive(&got))
		Expect(got.decision).To(Equal(api.ApprovalDecision{Message: "use make lint"}))
	})

	It("refuses an answer the request does not offer and keeps asking", func() {
		ask(context.Background())
		Eventually(pending).Should(HaveLen(1))
		status, body := post(pending()[0].ID, `{"approved":true,"scope":"session"}`)
		Expect(status).To(Equal(http.StatusBadRequest))
		Expect(body).To(ContainSubstring("does not offer scope"))
		Expect(pending()).To(HaveLen(1))
	})

	It("stops asking when the run is stopped", func() {
		ctx, cancel := context.WithCancel(context.Background())
		answers := ask(ctx)
		Eventually(pending).Should(HaveLen(1))
		cancel()
		var got answer
		Eventually(answers).Should(Receive(&got))
		Expect(got.err).To(MatchError(context.Canceled))
		Expect(got.decision.Allow).To(BeFalse())
		Expect(pending()).To(BeEmpty())
	})

	It("does not time out while someone decides, unless the run declares a limit", func() {
		previous := promptRuns
		promptRuns = broker
		DeferCleanup(func() { promptRuns = previous })
		Expect(renderedTimeout(agent)).To(Equal(approval.ProviderTimeout))
		limited := agent
		limited.Input.Budget.Timeout = "5m"
		Expect(renderedTimeout(limited)).To(Equal(5 * time.Minute))
	})

	Describe("questions", func() {
		attached := func(rendered PromptRenderResult) ai.Config {
			cfg := rendered.Config
			stream.attachPage(rendered, &cfg)
			return cfg
		}
		codex := func(mode string, permission api.PermissionMode) PromptRenderResult {
			rendered := PromptRenderResult{Provider: "openai", Mode: mode}
			rendered.Input.Permissions.Mode = permission
			return rendered
		}

		It("lets Codex in auto ask, waits past its deadline and hands it the answer", func() {
			cfg := attached(codex("agent", api.PermissionAuto))
			tools, err := aitools.ResolveDefinitions(cfg.Tools, aitools.ResolveOptions{})
			Expect(err).NotTo(HaveOccurred())
			Expect(tools).To(HaveLen(1))
			Expect(tools[0].NeedsApproval()).To(BeFalse(), "an approval could be granted without an answer")

			ctx, cancel := runclock.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			type result struct {
				output any
				err    error
			}
			results := make(chan result, 1)
			go func() {
				output, err := tools[0].Handler(ctx, map[string]any{"questions": []any{map[string]any{"text": "Which branch?"}}})
				results <- result{output, err}
			}()
			Eventually(pending).Should(HaveLen(1))
			Expect(pending()[0].Request.Kind).To(Equal(api.ApprovalKindQuestion))
			Consistently(results, "300ms").ShouldNot(Receive())
			status, body := post(pending()[0].ID, `{"approved":true,"updatedInput":{"answers":{"Which branch?":"main"}}}`)
			Expect(status).To(Equal(http.StatusAccepted), body)
			var got result
			Eventually(results).Should(Receive(&got))
			Expect(got.err).NotTo(HaveOccurred())
			Expect(got.output).To(Equal(map[string]any{"answers": []map[string]any{{"question": "Which branch?", "answer": []string{"main"}}}}))
		})

		It("tells the agent when the person declines", func() {
			tool := attached(codex("agent", "")).Tools[0]
			errs := make(chan error, 1)
			go func() {
				_, err := tool.Handler(context.Background(), map[string]any{"questions": []any{map[string]any{"text": "Which branch?"}}})
				errs <- err
			}()
			Eventually(pending).Should(HaveLen(1))
			status, _ := post(pending()[0].ID, `{"approved":false,"reason":"you decide"}`)
			Expect(status).To(Equal(http.StatusAccepted))
			Eventually(errs).Should(Receive(MatchError(ContainSubstring("you decide"))))
		})

		It("adds the tool only where the agent's own cannot reach the page and nothing denies it", func() {
			Expect(attached(agent).Tools).To(BeEmpty(), "Claude's agent asks with its own tool")
			bypass := agent
			bypass.Input.Permissions.Mode = api.PermissionBypass
			Expect(attached(bypass).Tools).To(HaveLen(1))
			Expect(attached(codex("cli", "")).Tools).To(HaveLen(1))
			Expect(attached(codex("api", "")).Tools).To(BeEmpty())
			denied := codex("agent", "")
			denied.Input.Permissions.Tools = api.Tools{"ask_user": api.ToolPolicyDeny}
			Expect(attached(denied).Tools).To(BeEmpty())

			unwatched := (&runBroker{runs: map[string]*runStream{}}).create("run-3")
			var cfg ai.Config
			unwatched.attachPage(codex("agent", ""), &cfg)
			Expect(cfg.Tools).To(BeEmpty())
		})
	})

	It("asks only where a page is there to answer", func() {
		plain := (&runBroker{runs: map[string]*runStream{}}).create("run-2")
		Expect(plain.approvalFunc(agent)).To(BeNil())

		bypass := agent
		bypass.Input.Permissions.Mode = api.PermissionBypass
		Expect(stream.approvalFunc(bypass)).To(BeNil())
		Expect(stream.approvalFunc(PromptRenderResult{Provider: "anthropic", Mode: "cli"})).To(BeNil())

		called := false
		own := agent
		own.Config = ai.Config{OnApproval: func(context.Context, api.ApprovalRequest) (api.ApprovalDecision, error) {
			called = true
			return api.ApprovalDecision{}, nil
		}}
		_, err := stream.approvalFunc(own)(context.Background(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(called).To(BeTrue(), "a host's own callback is kept")
	})
})
