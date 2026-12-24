package cli

import (
	"context"
	"errors"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/sandbox/substraterun"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// endedSessionSandbox refuses to resume any session, after the agent answered
// when answers is set, and starts new ones.
type endedSessionSandbox struct {
	wholeRunSandbox
	answers bool
	started []api.Spec
	session string
}

func (s *endedSessionSandbox) RunRemote(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
	req := in.Resolved.Spec
	if err := started(req); err != nil {
		return promptrun.Result{}, err
	}
	s.started = append(s.started, req)
	if req.SessionID != "" {
		if s.answers {
			in.OnEvent(0, ai.Event{Kind: ai.EventText, Text: "partial answer"})
		}
		return promptrun.Result{}, errors.New("No conversation found with session ID: " + req.SessionID)
	}
	return promptrun.Result{SessionID: s.session, Model: req.Model.Name, Response: &api.Response{Text: "done"}, Passed: true}, nil
}

var _ = Describe("resuming with a fallback model", func() {
	var sandbox *endedSessionSandbox
	var rendered PromptRenderResult
	BeforeEach(func() {
		openCLIRecordDB()
		sandbox = &endedSessionSandbox{session: uuid.NewString()}
		api.RegisterSandbox(api.SandboxSubstrate, func(api.SandboxConfig) (api.Sandbox, error) { return sandbox, nil })
		DeferCleanup(func() { api.RegisterSandbox(api.SandboxSubstrate, substraterun.Substrate) })
		render := func(model string) PromptRenderResult {
			out := testRenderedPrompt(api.Model{Name: model, Provider: api.Anthropic, Mode: api.ModeCLI})
			out.Input.SetCwd(GinkgoT().TempDir())
			out.Input.Budget.Timeout = "10s"
			out.Input.Sandbox = &api.SandboxRef{Mode: api.SandboxSubstrate, Backend: "test-resume"}
			out.Config.SandboxSelection = &api.SandboxConfig{Kind: api.SandboxSubstrate, Name: "test-resume"}
			return out
		}
		rendered = render("claude-sonnet-5")
		ended := uuid.NewString()
		rendered.Input.SessionID, rendered.Config.SessionID = ended, ended
		rendered.resumeFallback = func() (PromptRenderResult, error) {
			fallback := render("claude-opus-5-5")
			fallback.replacesResume = true
			return fallback, nil
		}
	})

	launch := func(ctx context.Context) (PromptRunResult, PromptRunSummary, error) {
		GinkgoHelper()
		run, err := launchAsyncRun(promptLaunch{Rendered: rendered, SessionKey: uuid.NewString()})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(promptRuns.remove, run.RunID)
		summary, err := AwaitPromptRun(ctx, run.RunID)
		return run, summary, err
	}
	attempts := func() []string {
		models := []string{}
		for _, spec := range sandbox.started {
			models = append(models, spec.Model.Name)
		}
		return models
	}

	It("starts a new session on that model under the same run when the session cannot be resumed", func(ctx SpecContext) {
		run, summary, err := launch(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(attempts()).To(Equal([]string{"claude-sonnet-5", "claude-opus-5-5"}))
		Expect(sandbox.started[1].SessionID).To(BeEmpty())
		Expect([]any{summary.RunID, summary.Success, summary.SessionID, summary.Model}).To(Equal([]any{run.RunID, true, sandbox.session, "claude-opus-5-5"}))
		promptRuns.remove(run.RunID)
		Expect(GetPromptRunStatus(ctx, run.RunID)).To(Equal(PromptRunStatus{Success: true}), "the recorded run reads as its fallback's outcome")
	})

	It("does not repeat the work of a session that answered before it failed", func(ctx SpecContext) {
		sandbox.answers = true
		_, _, err := launch(ctx)
		Expect(err).To(MatchError(ContainSubstring("No conversation found")))
		Expect(attempts()).To(Equal([]string{"claude-sonnet-5"}))
	})

	It("fails without a fallback, and the recorded run says why", func(ctx SpecContext) {
		rendered.resumeFallback = nil
		run, _, err := launch(ctx)
		Expect(err).To(MatchError(ContainSubstring("No conversation found")))
		promptRuns.remove(run.RunID)
		status, err := GetPromptRunStatus(ctx, run.RunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(And(HaveField("Running", false), HaveField("Success", false), HaveField("Error", ContainSubstring("No conversation found"))))
		_, err = GetPromptRunStatus(ctx, uuid.NewString())
		Expect(err).To(MatchError(ErrUnknownPromptRun))
	})

	It("renders the fallback from the same prompt and variables on its own model, without the session", func(ctx SpecContext) {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		options := AIPromptOptions{}
		options.Prompt, options.Model, options.Resume, options.ResumeFallback = "Fix the heading", "cli:sonnet", "session-1", "cli:opus"
		out, err := RenderPrompt(ctx, PromptInvocation{Options: options, Stdin: strings.NewReader("")})
		Expect(err).NotTo(HaveOccurred())
		Expect(out.Input.SessionID).To(Equal("session-1"))
		fallback, err := out.resumeFallback()
		Expect(err).NotTo(HaveOccurred())
		Expect([]string{fallback.Input.SessionID, fallback.User}).To(Equal([]string{"", out.User}))
		Expect([]string{out.Model, fallback.Model}).To(And(HaveEach(Not(BeEmpty())), Not(HaveExactElements(out.Model, out.Model))))
	})

	It("refuses a fallback without a session to resume, or on an unusable model", func(ctx SpecContext) {
		for _, options := range []AIRuntimeOptions{{ResumeFallback: "cli:opus"}, {Resume: "session-1", ResumeFallback: "teleport:opus"}} {
			prompt := AIPromptOptions{AIRuntimeOptions: options}
			prompt.Prompt, prompt.Model = "Fix", "cli:sonnet"
			_, err := RenderPrompt(ctx, PromptInvocation{Options: prompt, Stdin: strings.NewReader("")})
			Expect(err).To(MatchError(ContainSubstring("--resume-fallback")))
		}
	})
})
