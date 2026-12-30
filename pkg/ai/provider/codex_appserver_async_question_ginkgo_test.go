package provider

import (
	"context"
	"encoding/json"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex app-server async questions", func() {
	asked := json.RawMessage(`{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","id":"call-1","text":"Which colour?\n- teal\n- coral","phase":"final_answer","delivery":"async","questions":[{"title":"Which colour?","options":["teal","coral"]}]}}`)

	ask := func(onApproval api.ApprovalFunc, run ai.Request) (*turnState, func() []any) {
		c, turn := codexApprovalHarness(onApproval, run)
		sent := codexWire(c)
		c.handleNotification("item/completed", asked)
		return turn, func() []any {
			input, _ := sent("turn/steer")["input"].([]any)
			return input
		}
	}
	reply := func(text string) []any { return []any{map[string]any{"type": "text", "text": text}} }

	It("reach the person as a typed question, and their answer is sent into the turn", func() {
		recorder := &approvalRecorder{decision: api.ApprovalDecision{Allow: true, UpdatedInput: map[string]any{"answers": map[string]any{"Which colour?": "teal"}}}}
		_, steered := ask(recorder.approve, workspaceRun)

		Eventually(steered).Should(Equal(reply("Which colour?\nAnswer: teal")))
		Expect(recorder.received()).To(HaveLen(1))
		request := recorder.received()[0]
		Expect(request.Validate()).To(Succeed())
		Expect(request).To(And(HaveField("Kind", api.ApprovalKindQuestion), HaveField("Tool", "AskUserQuestion"), HaveField("ToolUseID", "call-1"), HaveField("SessionID", "thread-1")))
		Expect(request.Questions).To(Equal([]api.TerminalQuestion{{Text: "Which colour?", Options: []string{"teal", "coral"}}}))
	})

	It("tell the agent when the person declines", func() {
		recorder := &approvalRecorder{decision: api.ApprovalDecision{Message: "pick yourself"}}
		_, steered := ask(recorder.approve, workspaceRun)
		Eventually(steered).Should(Equal(reply("The question was declined: pick yourself")))
	})

	It("are refused without asking when the run's tool permissions deny questions", func() {
		recorder := &approvalRecorder{decision: api.ApprovalDecision{Allow: true}}
		run := workspaceRun
		run.Permissions.Tools = api.Tools{api.ToolAskUser: api.ToolPolicyDeny}
		_, steered := ask(recorder.approve, run)
		Eventually(steered).Should(ContainElement(HaveKeyWithValue("text", ContainSubstring("Continue without an answer"))))
		Expect(recorder.received()).To(BeEmpty())
	})

	It("don't leave the agent waiting when nobody can answer", func() {
		_, steered := ask(nil, workspaceRun)
		Eventually(steered).Should(ContainElement(HaveKeyWithValue("text", ContainSubstring("Continue without an answer"))))
	})

	Describe("when the agent ends its turn before the answer", func() {
		ended := json.RawMessage(`{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}`)
		var (
			c       *CodexAppServer
			turn    *turnState
			sent    func(string) map[string]any
			answers chan api.ApprovalDecision
		)
		BeforeEach(func() {
			answers = make(chan api.ApprovalDecision)
			c, turn = codexApprovalHarness(func(ctx context.Context, _ api.ApprovalRequest) (api.ApprovalDecision, error) {
				select {
				case decision := <-answers:
					return decision, nil
				case <-ctx.Done():
					return api.ApprovalDecision{}, ctx.Err()
				}
			}, workspaceRun)
			turn.ctx, turn.cancelQuestions = context.WithCancel(context.Background())
			turn.req = workspaceRun
			sent = codexWire(c)
			c.handleNotification("item/completed", asked)
			c.handleNotification("turn/completed", ended)
			Consistently(turn.terminal, "100ms").ShouldNot(BeClosed(), "the question is still open")
		})
		results := func() (out []ai.Event) {
			for _, event := range drainEvents(turn) {
				if event.Kind == ai.EventResult {
					out = append(out, event)
				}
			}
			return out
		}

		It("keeps the question open and continues with the answer in a new turn", func() {
			answers <- api.ApprovalDecision{Allow: true, UpdatedInput: map[string]any{"answers": map[string]any{"Which colour?": "coral"}}}
			Eventually(func() any { return sent("turn/start")["input"] }).Should(Equal(reply("Which colour?\nAnswer: coral")))
			Expect(sent("turn/steer")).To(BeEmpty())
			Expect(turn.terminal).NotTo(BeClosed())
			Expect(results()).To(BeEmpty())

			Eventually(func() bool { return turn.questionOpen() }).Should(BeFalse())
			c.handleNotification("turn/completed", ended)
			Expect(turn.terminal).To(BeClosed())
			Expect(results()).To(HaveLen(1))
		})

		It("ends when the person interrupts it", func() {
			Expect(c.Interrupt(context.Background())).To(Succeed())
			Expect(turn.terminal).To(BeClosed())
			Expect(sent("turn/start")).To(BeEmpty())
		})
	})

	It("don't hold a finished turn open when nobody can answer", func() {
		c, turn := codexApprovalHarness(nil, workspaceRun)
		codexWire(c)
		c.handleNotification("item/completed", asked)
		c.handleNotification("turn/completed", json.RawMessage(`{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}`))
		Eventually(turn.terminal).Should(BeClosed())
	})

	It("send nothing once the turn is over", func() {
		waiting := make(chan struct{})
		returned := make(chan struct{})
		c, turn := codexApprovalHarness(func(ctx context.Context, _ api.ApprovalRequest) (api.ApprovalDecision, error) {
			defer close(returned)
			close(waiting)
			<-ctx.Done()
			return api.ApprovalDecision{}, ctx.Err()
		}, workspaceRun)
		turn.ctx, turn.cancelQuestions = context.WithCancel(context.Background())
		sent := codexWire(c)
		c.handleNotification("item/completed", asked)
		<-waiting
		turn.finish()
		<-returned
		Consistently(func() map[string]any { return sent("turn/steer") }, "200ms").Should(BeEmpty())
	})

	It("stay in the transcript, apart from the text around them, and are not the turn's result", func() {
		turn, _ := ask(nil, workspaceRun)
		Expect(<-turn.ch).To(And(HaveField("Kind", ai.EventText), HaveField("Text", "\n\nWhich colour?\n- teal\n- coral\n\n")))
		Expect(turn.lastAgentMessage).To(BeEmpty())
	})
})
