package aichat

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/flanksource/captain/pkg/api"
)

// AskUserToolName is the tool a chat agent asks the person questions with.
const AskUserToolName = "ask_user"

const (
	askUserQuestions = "questions"
	askUserAnswers   = "answers"
)

// askUserTool is an ask-policy tool, so the turn waits on it exactly as it does
// on an approval: the request is durable and the person's answers arrive as the
// decision's updated input.
func askUserTool() api.ToolDefinition {
	readOnly := true
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return api.ToolDefinition{
		Name: AskUserToolName,
		Description: "Ask the user questions only they can answer, and wait for the answers. " +
			"Use it instead of asking in your reply. Offer options whenever the likely answers are known.",
		InputSchema: map[string]any{
			"type": "object", "required": []any{askUserQuestions},
			"properties": map[string]any{
				askUserQuestions: map[string]any{
					"type": "array", "minItems": 1,
					"items": map[string]any{
						"type": "object", "required": []any{"text"},
						"properties": map[string]any{
							"text":        text("The question"),
							"context":     text("Why it matters, or what depends on the answer"),
							"options":     map[string]any{"type": "array", "items": text("A suggested answer")},
							"multiSelect": map[string]any{"type": "boolean", "description": "Let the user pick several options"},
						},
					},
				},
			},
		},
		ReadOnlyHint: &readOnly, DefaultPermission: api.ToolPolicyAsk, AsksUser: true,
		Handler: answeredQuestions,
	}
}

// AskUserTool is ask_user for a host that puts the questions to the person
// itself: the call waits in ask, not in an approval, so no permission mode
// answers it and no approval broker is needed.
func AskUserTool(ask api.ApprovalFunc) api.ToolDefinition {
	tool := askUserTool()
	tool.DefaultPermission = api.ToolPolicyAllow
	tool.Handler = func(ctx context.Context, input map[string]any) (any, error) {
		request, err := typedApproval(api.ApprovalRequest{Tool: AskUserToolName, Input: input})
		if err != nil {
			return nil, err
		}
		decision, err := ask(ctx, request)
		if err != nil {
			return nil, err
		}
		if !decision.Allow {
			return nil, fmt.Errorf("the user did not answer: %s", cmp.Or(decision.Message, "they declined the questions"))
		}
		return answeredQuestions(ctx, answeredInput(input, decision.UpdatedInput))
	}
	return tool
}

func answeredQuestions(_ context.Context, input map[string]any) (any, error) {
	questions, err := api.TerminalQuestionsFromInput(input)
	if err != nil {
		return nil, err
	}
	answers, err := api.AnswersForQuestions(questions, input[askUserAnswers])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", AskUserToolName, err)
	}
	out := make([]map[string]any, len(answers))
	for i, answer := range answers {
		out[i] = map[string]any{"question": answer.Question.Text, "answer": answer.Choices}
	}
	return map[string]any{askUserAnswers: out}, nil
}

// typedApproval turns an ask_user call into the question request hosts render a
// form for. Every other tool is approved as it was raised.
func typedApproval(request api.ApprovalRequest) (api.ApprovalRequest, error) {
	if request.Tool != AskUserToolName {
		return request, nil
	}
	questions, err := api.TerminalQuestionsFromInput(request.Input)
	if err != nil {
		return request, fmt.Errorf("%s: %w", AskUserToolName, err)
	}
	request.Kind, request.Questions = api.ApprovalKindQuestion, questions
	return request, nil
}

// answeredInput is the input an approved ask_user call runs with: the questions
// the agent asked and only the person's answers to them.
func answeredInput(asked, updated map[string]any) map[string]any {
	input := maps.Clone(asked)
	if input == nil {
		input = map[string]any{}
	}
	input[askUserAnswers] = updated[askUserAnswers]
	return input
}

// answeredDecisionInput is answeredInput for a turn that suspended, whose input
// and answer were both stored.
func answeredDecisionInput(asked json.RawMessage, updated any) (map[string]any, error) {
	var input map[string]any
	if err := json.Unmarshal(asked, &input); err != nil {
		return nil, fmt.Errorf("decode %s input: %w", AskUserToolName, err)
	}
	answers, _ := updated.(map[string]any)
	return answeredInput(input, answers), nil
}
