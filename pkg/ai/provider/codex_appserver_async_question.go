package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/flanksource/captain/pkg/ai"
	aitools "github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
)

// codexAsyncQuestion is one question of Codex's request_user_input_async tool.
// The model has it whatever tools.experimental_request_user_input says. It
// arrives as an agent message, not a request, and Codex reads the reply as the
// next user message of the turn.
type codexAsyncQuestion struct {
	Title   string   `json:"title"`
	Options []string `json:"options"`
}

// asyncQuestions are the questions of a turn still waiting for a reply. Codex
// may end its turn without waiting, so a turn that completes with one open is
// held: its answer continues the thread in a new turn, as the same run.
type asyncQuestions struct {
	mu   sync.Mutex
	open int
	// held is the turn/completed kept back, or nil while the turn runs.
	held json.RawMessage
	// replying serializes replies, so a second one finds the turn the first started.
	replying sync.Mutex
}

func (ts *turnState) openQuestion() {
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	ts.questions.open++
}

func (ts *turnState) questionOpen() bool {
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	return ts.questions.open > 0
}

// holdForAnswer keeps back the end of a turn that completed with a question
// open. One that failed or was interrupted ends regardless.
func (ts *turnState) holdForAnswer(completed json.RawMessage) bool {
	turn := parseAppServerNotif(completed).Turn
	if turn != nil && (turn.Status == "failed" || turn.Status == "interrupted") {
		return false
	}
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	if ts.questions.open == 0 {
		return false
	}
	ts.questions.held = completed
	return true
}

// releaseHeld gives up on the open questions of a held turn and returns the
// turn/completed that ends it, or nil when none is held.
func (ts *turnState) releaseHeld() json.RawMessage {
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	held := ts.questions.held
	if held != nil {
		ts.questions.held, ts.questions.open = nil, 0
	}
	return held
}

// closeQuestion counts one question as dealt with, and returns the held
// turn/completed when it was the last one a held turn waited for.
func (ts *turnState) closeQuestion() json.RawMessage {
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	if ts.questions.open > 0 {
		ts.questions.open--
	}
	if ts.questions.open > 0 {
		return nil
	}
	held := ts.questions.held
	ts.questions.held = nil
	return held
}

func (ts *turnState) isHeld() bool {
	ts.questions.mu.Lock()
	defer ts.questions.mu.Unlock()
	return ts.questions.held != nil
}

// answerAsyncQuestion puts the questions to the person and sends the reply into
// the turn. A question nobody will answer gets a reply too, or the agent waits
// for one that never comes.
func (c *CodexAppServer) answerAsyncQuestion(ts *turnState, item *appServerItemBody) {
	reply, err := c.asyncQuestionReply(ts, item)
	ts.questions.replying.Lock()
	defer ts.questions.replying.Unlock()
	if ts.ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Warnf("[codex-appserver] question %s: %v", item.ID, err)
		reply = fmt.Sprintf("Your question can't be answered: %v. Continue without an answer, and report it if you are blocked.", err)
	}
	// An agent that already finished needs no telling that nobody answered.
	if err == nil || !ts.isHeld() {
		if err := c.sendAsyncReply(ts, reply); err != nil && ts.ctx.Err() == nil {
			ts.send(ai.Event{Kind: ai.EventError, Error: fmt.Sprintf("send the answer to codex question %s: %v", item.ID, err), Model: ts.model})
		}
	}
	if held := ts.closeQuestion(); held != nil {
		c.handleNotification("turn/completed", held)
	}
}

// sendAsyncReply steers the reply into the running turn, or starts the turn
// that carries on with it when the agent has ended its own.
func (c *CodexAppServer) sendAsyncReply(ts *turnState, reply string) error {
	if !ts.isHeld() {
		err := c.Steer(ts.ctx, ai.Request{Prompt: api.Prompt{User: reply}})
		if err == nil || !errors.Is(err, api.ErrNoActiveTurn) || !ts.isHeld() {
			return err
		}
	}
	req := ts.req
	req.Prompt = api.Prompt{User: reply, Schema: req.Prompt.Schema, SchemaJSON: req.Prompt.SchemaJSON}
	threadID, _ := ts.ids()
	// Taken before the new turn starts: its own turn/completed must not be
	// mistaken for the one held.
	ts.questions.mu.Lock()
	held := ts.questions.held
	ts.questions.held = nil
	ts.questions.mu.Unlock()
	turnID, err := c.startTurn(ts.ctx, req, threadID, ts.outputSchema)
	if err != nil {
		ts.questions.mu.Lock()
		ts.questions.held = held
		ts.questions.mu.Unlock()
		return err
	}
	ts.setIDs(threadID, turnID)
	return nil
}

func (c *CodexAppServer) asyncQuestionReply(ts *turnState, item *appServerItemBody) (string, error) {
	posture := c.currentPosture()
	if !posture.run.Permissions.Tools.AllowsQuestions(api.OpenAI) {
		return "", fmt.Errorf("this run's tool permissions deny questions")
	}
	if c.cfg.OnApproval == nil {
		return "", fmt.Errorf("nobody is there to answer")
	}
	threadID, turnID := ts.ids()
	approval, err := codexAsyncApproval(item, threadID, turnID)
	if err != nil {
		return "", err
	}
	if reason, denied, err := aitools.ApprovalDenial(posture.toolPolicy(), approval); err != nil || denied {
		if err != nil {
			return "", err
		}
		return "", fmt.Errorf("%s", reason)
	}
	decision, err := c.cfg.OnApproval(ts.ctx, approval)
	if err != nil {
		return "", err
	}
	if !decision.Allow {
		return strings.TrimSuffix("The question was declined: "+strings.TrimSpace(decision.Message), ": "), nil
	}
	answers, err := api.AnswersForQuestions(approval.Questions, decision.UpdatedInput["answers"])
	if err != nil {
		return "", err
	}
	lines := make([]string, 0, len(answers))
	for _, answer := range answers {
		lines = append(lines, fmt.Sprintf("%s\nAnswer: %s", answer.Question.Text, strings.Join(answer.Choices, ", ")))
	}
	return strings.Join(lines, "\n\n"), nil
}

func codexAsyncApproval(item *appServerItemBody, threadID, turnID string) (api.ApprovalRequest, error) {
	asked := make([]any, 0, len(item.Questions))
	for _, question := range item.Questions {
		entry := map[string]any{"question": question.Title}
		if len(question.Options) > 0 {
			options := make([]any, 0, len(question.Options))
			for _, label := range question.Options {
				options = append(options, map[string]any{"label": label})
			}
			entry["options"] = options
		}
		asked = append(asked, entry)
	}
	input := map[string]any{"questions": asked}
	questions, err := api.TerminalQuestionsFromInput(input)
	if err != nil {
		return api.ApprovalRequest{}, fmt.Errorf("codex questions: %w", err)
	}
	return api.ApprovalRequest{
		Tool: "AskUserQuestion", Input: input, ToolUseID: item.ID, SessionID: threadID, TurnID: turnID,
		Kind: api.ApprovalKindQuestion, Questions: questions, LegacyContract: true,
	}, nil
}
