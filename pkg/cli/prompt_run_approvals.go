package cli

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/runclock"
	"github.com/google/uuid"
)

// RunApproval is a tool call the agent is waiting for an answer on. The run's
// page answers it with POST /{runId}/approvals/{id}.
type RunApproval struct {
	ID      string              `json:"id"`
	Request api.ApprovalRequest `json:"request"`
	answer  chan api.ApprovalDecision
}

// RunApprovalAnswer is the body of an answer, as SessionHandler's approval route
// takes it.
type RunApprovalAnswer struct {
	Approved     bool                     `json:"approved"`
	Reason       string                   `json:"reason,omitempty"`
	UpdatedInput map[string]any           `json:"updatedInput,omitempty"`
	Interrupt    bool                     `json:"interrupt,omitempty"`
	Scope        api.ApprovalScope        `json:"scope,omitempty"`
	Grants       *api.NativeSandboxPolicy `json:"grants,omitempty"`
}

// enableApprovals has every run launched from now on ask its page before a tool
// that needs approval, as a terminal run asks its terminal. Without it nobody is
// known to be there to answer, and the agent refuses the tool instead.
func (b *runBroker) enableApprovals() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.approvals = true
}

func (b *runBroker) asksPage() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.approvals
}

// approvalFunc is how a run asks for approval: the host's own callback when it
// set one, the page when there is one, or nil.
func (s *runStream) approvalFunc(rendered PromptRenderResult) api.ApprovalFunc {
	if !s.asksApprovals || !raisesApprovals(rendered) {
		return rendered.Config.OnApproval
	}
	return s.askApproval
}

// attachPage has cfg reach the person on the run's page: its approvals, and a
// question tool for an agent whose own cannot reach them.
func (s *runStream) attachPage(rendered PromptRenderResult, cfg *ai.Config) {
	cfg.OnApproval = s.approvalFunc(rendered)
	provider, _ := api.ProviderByName(rendered.Provider)
	runtime := api.RuntimeOf(provider, api.RuntimeMode(rendered.Mode))
	native := provider == api.Anthropic && runtime.Mode == api.ModeAgent && cfg.OnApproval != nil
	if !s.asksApprovals || native || promptrun.Relocates(*cfg) || questionsUnavailable(runtime, rendered.Input) != "" {
		return
	}
	named := func(tool api.ToolDefinition) bool { return tool.Name == aichat.AskUserToolName }
	if _, inline := rendered.Input.Tools[aichat.AskUserToolName]; inline || slices.ContainsFunc(cfg.Tools, named) {
		return
	}
	cfg.Tools = append(slices.Clone(cfg.Tools), aichat.AskUserTool(s.askApproval))
}

// questionsUnavailable is why the agent of a run with a page cannot ask the
// person on it questions, or empty when it can.
func questionsUnavailable(runtime api.Runtime, spec ai.Request) string {
	switch provider := providerOf(runtime); {
	case provider == nil:
		return ""
	case !spec.Permissions.Tools.AllowsQuestions(provider):
		return "This run's tool permissions don't let the agent ask you questions."
	case runtime.Mode == api.ModeCmux:
		return "In cmux mode the agent asks its questions in its own terminal, not here."
	case runtime.Mode == api.ModeAPI || !api.SupportsCallerTools(provider, runtime.Mode):
		return fmt.Sprintf("The agent can't ask you questions in %s mode.", runtime.Mode)
	}
	return ""
}

func (s *runStream) askApproval(ctx context.Context, request api.ApprovalRequest) (api.ApprovalDecision, error) {
	if err := request.Validate(); err != nil {
		return api.ApprovalDecision{}, fmt.Errorf("approval: %w", err)
	}
	// Time spent waiting for the person is not the run's.
	defer runclock.Pause(ctx)()
	approval := RunApproval{ID: uuid.NewString(), Request: request, answer: make(chan api.ApprovalDecision, 1)}
	s.mu.Lock()
	s.setApprovalsLocked(append(slices.Clone(s.approvals), approval))
	s.mu.Unlock()
	select {
	case decision := <-approval.answer:
		return decision, nil
	case <-ctx.Done():
		s.mu.Lock()
		s.removeApprovalLocked(approval.ID)
		s.mu.Unlock()
		return api.ApprovalDecision{}, fmt.Errorf("approval: waiting for an answer about %q: %w", request.Tool, ctx.Err())
	}
}

func (s *runStream) answerApproval(id string, decision api.ApprovalDecision) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	index := slices.IndexFunc(s.approvals, func(a RunApproval) bool { return a.ID == id })
	if index < 0 {
		return newChatError(http.StatusConflict, "this approval is no longer waiting for an answer")
	}
	approval := s.approvals[index]
	if err := decision.Validate(approval.Request); err != nil {
		return newChatError(http.StatusBadRequest, err.Error())
	}
	approval.answer <- decision
	s.removeApprovalLocked(id)
	return nil
}

func (s *runStream) removeApprovalLocked(id string) {
	s.setApprovalsLocked(slices.DeleteFunc(slices.Clone(s.approvals), func(a RunApproval) bool { return a.ID == id }))
}

// setApprovalsLocked replaces the list, never edits it: snapshots share it.
func (s *runStream) setApprovalsLocked(approvals []RunApproval) {
	s.approvals = approvals
	s.publishEventLocked(runStreamEvent{name: "approvals", data: approvals})
}

func handlePromptRunApproval(b *runBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream, ok := b.get(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		var body RunApprovalAnswer
		if !decodeChatRequest(w, r, &body) {
			return
		}
		err := stream.answerApproval(r.PathValue("approvalId"), api.ApprovalDecision{
			Allow: body.Approved, Message: body.Reason, UpdatedInput: body.UpdatedInput,
			Interrupt: body.Interrupt, Scope: body.Scope, Grants: body.Grants,
		})
		if err != nil {
			writeChatError(w, err)
			return
		}
		writeChatJSON(w, http.StatusAccepted, map[string]string{"status": "answered"})
	}
}
