package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/clicky/task"
	flanksourceContext "github.com/flanksource/commons/context"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// scriptedAgent is a live agent session whose turns run a script. A turn with
// hold set stays open until it is interrupted.
type scriptedAgent struct {
	mu       sync.Mutex
	requests []api.Spec
	turn     func(n int, req api.Spec)
	hold     map[int]bool
	costUSD  float64
	open     chan struct{}
}

func (p *scriptedAgent) Execute(context.Context, api.Spec) (*api.Response, error) {
	return nil, fmt.Errorf("a chat streams its turns")
}
func (p *scriptedAgent) GetModel() string { return "claude-sonnet-5" }
func (p *scriptedAgent) GetRuntime() api.Runtime {
	return api.RuntimeOf(api.Anthropic, api.ModeAgent)
}

func (p *scriptedAgent) ExecuteStream(_ context.Context, req api.Spec) (<-chan api.Event, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	n := len(p.requests)
	held := p.hold[n]
	if held {
		p.open = make(chan struct{})
	}
	open := p.open
	p.mu.Unlock()
	events := make(chan api.Event)
	go func() {
		defer close(events)
		events <- api.Event{Kind: ai.EventSystem, SessionID: "provider-session"}
		if held {
			<-open
			return
		}
		if p.turn != nil {
			p.turn(n, req)
		}
		events <- api.Event{Kind: ai.EventText, Text: fmt.Sprintf("answer %d", n)}
		events <- api.Event{Kind: ai.EventResult, Success: true, CostUSD: p.costUSD}
	}()
	return events, nil
}

func (p *scriptedAgent) Interrupt(context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open == nil {
		return fmt.Errorf("scripted: %w to interrupt", api.ErrNoActiveTurn)
	}
	close(p.open)
	p.open = nil
	return nil
}

func (p *scriptedAgent) prompts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.requests))
	for i, req := range p.requests {
		out[i] = req.Prompt.User
	}
	return out
}

var _ = Describe("a chat with a workflow", func() {
	var (
		dir   string
		agent *scriptedAgent
	)
	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		agent = &scriptedAgent{hold: map[int]bool{}}
	})

	// converse starts the chat on the scripted agent and returns it with its
	// eventual result.
	converse := func(workflow *api.Workflow, budget api.Budget) (*chatSession, task.TypedTask[PromptRunSummary]) {
		GinkgoHelper()
		model := api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeAgent}
		rendered := PromptRenderResult{
			Name: "workflow-chat", Model: model.Name, Provider: model.Provider.Name, Mode: string(model.Mode),
			Input:  ai.Request{Model: model, Prompt: api.Prompt{User: "fix the build"}, Workflow: workflow, Budget: budget},
			Config: ai.Config{Model: model},
		}
		rendered.Input.SetCwd(dir)
		chat := newChatSession("workflow-chat", rendered, 0, newRunStream(), nil)
		handle := task.StartTask("workflow chat", func(_ flanksourceContext.Context, t *task.Task) (PromptRunSummary, error) {
			t.SetBackground(true)
			chat.attach(agent, agent, t)
			return chat.converse(t.Context(), t, rendered.Input)
		}, task.WithSlots(0))
		DeferCleanup(func() {
			handle.Cancel()
			handle.WaitFor()
		})
		return chat, handle
	}
	status := func(chat *chatSession) func() string {
		return func() string {
			if ended, _, message := chat.stream.state(); ended {
				return "ended: " + message
			}
			_, _, state := chat.projection()
			return state.Status
		}
	}
	summaryOf := func(chat *chatSession) PromptRunSummary {
		GinkgoHelper()
		_, _, state := chat.projection()
		Expect(state.Summary).NotTo(BeNil())
		return *state.Summary
	}
	say := func(chat *chatSession, text string) {
		GinkgoHelper()
		_, err := chat.send(context.Background(), ChatMessageRequest{Text: text})
		Expect(err).NotTo(HaveOccurred())
	}
	write := func(name string) { _ = os.WriteFile(filepath.Join(dir, name), nil, 0o600) }

	It("runs its checks after the first turn and after every follow-up", func() {
		checks := &api.Workflow{Verify: &api.Verify{Commands: []string{"sh -c 'echo x >> checks'"}}}
		chat, handle := converse(checks, api.Budget{})
		Eventually(status(chat)).Should(Equal("idle"))
		Expect(summaryOf(chat).Success).To(BeTrue())
		Expect(os.ReadFile(filepath.Join(dir, "checks"))).To(Equal([]byte("x\n")))

		say(chat, "now explain it")
		Eventually(func() ([]byte, error) { return os.ReadFile(filepath.Join(dir, "checks")) }).Should(Equal([]byte("x\nx\n")))
		Eventually(status(chat)).Should(Equal("idle"))
		Expect(agent.prompts()).To(Equal([]string{"fix the build", "now explain it"}))

		Expect(chat.finish()).To(Succeed())
		summary, err := handle.GetResult()
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.Success).To(BeTrue())
	})

	It("waits for the person when a check fails, and a follow-up can fix it", func() {
		agent.turn = func(n int, _ api.Spec) {
			if n == 2 {
				write("fixed")
			}
		}
		chat, handle := converse(&api.Workflow{Verify: &api.Verify{Commands: []string{"test -f fixed"}}}, api.Budget{})
		Eventually(status(chat)).Should(Equal("idle"))
		failed := summaryOf(chat)
		Expect(failed.Success).To(BeFalse())
		Expect(failed.Error).NotTo(BeEmpty())

		say(chat, "create the file")
		Eventually(func() bool { return status(chat)() == "idle" && summaryOf(chat).Success }).Should(BeTrue())
		Expect(chat.finish()).To(Succeed())
		summary, err := handle.GetResult()
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.Success).To(BeTrue())
	})

	It("ends unsuccessful when it is finished with a check still failing", func() {
		chat, handle := converse(&api.Workflow{Verify: &api.Verify{Commands: []string{"false"}}}, api.Budget{})
		Eventually(status(chat)).Should(Equal("idle"))
		Expect(chat.finish()).To(Succeed())
		summary, err := handle.GetResult()
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.Success).To(BeFalse())
	})

	It("runs no check on a turn the person interrupted, and takes a follow-up", func() {
		agent.hold[1] = true
		chat, _ := converse(&api.Workflow{Verify: &api.Verify{Commands: []string{"touch checked"}}}, api.Budget{})
		Eventually(status(chat)).Should(Equal("running"))
		_, err := chat.interrupt(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Eventually(status(chat)).Should(Equal("idle"))
		Expect(filepath.Join(dir, "checked")).NotTo(BeAnExistingFile())

		say(chat, "try again")
		Eventually(func() string { return filepath.Join(dir, "checked") }).Should(BeAnExistingFile())
		Eventually(status(chat)).Should(Equal("idle"))
		Expect(summaryOf(chat).Success).To(BeTrue())
	})

	It("stops a running check when the person interrupts it", func(ctx SpecContext) {
		chat, _ := converse(&api.Workflow{Verify: &api.Verify{Commands: []string{"sh -c 'touch started; sleep 60'"}}}, api.Budget{})
		Eventually(func() string { return filepath.Join(dir, "started") }).Should(BeAnExistingFile())
		_, err := chat.interrupt(ctx)
		Expect(err).NotTo(HaveOccurred())
		Eventually(status(chat), "10s").Should(Equal("idle"))
	})

	It("reports the cost of every turn when it has no workflow too", func() {
		agent.costUSD = 0.6
		chat, _ := converse(nil, api.Budget{})
		Eventually(status(chat)).Should(Equal("idle"))
		say(chat, "more")
		Eventually(func() bool { return len(agent.prompts()) == 2 && status(chat)() == "idle" }).Should(BeTrue())
		Expect(summaryOf(chat).CostUSD).To(BeNumerically("~", 1.2, 0.001))
	})

	It("spends one budget across its turns", func() {
		agent.costUSD = 0.6
		chat, handle := converse(&api.Workflow{Verify: &api.Verify{Commands: []string{"true"}}}, api.Budget{Cost: 1})
		Eventually(status(chat)).Should(Equal("idle"))
		say(chat, "more")
		Eventually(func() bool { return len(agent.prompts()) == 2 && status(chat)() == "idle" }).Should(BeTrue())
		Expect(summaryOf(chat).CostUSD).To(BeNumerically("~", 1.2, 0.001))
		say(chat, "even more")
		_, err := handle.GetResult()
		Expect(err).To(MatchError(ai.ErrBudgetExceeded))
		Expect(agent.prompts()).To(HaveLen(2))
	})
})

var _ = Describe("launching a chat with a workflow", func() {
	launch := func(prompt string) PromptRunResult {
		GinkgoHelper()
		rendered := workflowRendered(&api.Verify{Commands: []string{"true"}})
		rendered.Input.Prompt.User = prompt
		rendered.Input.SetCwd(GinkgoT().TempDir())
		// A missing attachment ends a generating run before a provider is built.
		if prompt != "" {
			rendered.Input.Prompt.Attachments = []api.AttachmentRef{{Path: filepath.Join(rendered.Input.Cwd(), "missing.png")}}
		}
		run, err := launchRendered(context.Background(), promptLaunch{Rendered: rendered, Chat: true})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(promptRuns.remove, run.RunID)
		return run
	}

	It("is a chat", func() {
		Expect(launch("fix the build").Chat).To(BeTrue())
	})

	It("is a plain run when there is only something to verify", func() {
		run := launch("")
		Expect(run.Chat).To(BeFalse())
		summary, err := AwaitPromptRun(context.Background(), run.RunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.Success).To(BeTrue())
	})
})
