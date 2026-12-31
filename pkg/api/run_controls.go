package api

import (
	"slices"
	"strings"
)

// The run controls are permissions.tools names captain itself enforces, so they
// mean the same on every runtime, including ones with no per-tool filter.
const (
	// ToolAskUser governs whether the agent may ask a person questions. A deny
	// stops it; anything else lets it, when someone is there to answer.
	ToolAskUser = "ask_user"
	// ToolSetPermissionMode and ToolSetModel govern changing a live run's
	// permission mode and model. A deny takes the control from the person
	// watching; unset leaves it. Only an allow gives the agent its own switch.
	ToolSetPermissionMode = "set_permission_mode"
	ToolSetModel          = "set_model"
)

const enterPlanModeTool = "EnterPlanMode"

// questionTools are the agents' own names for asking, which a spec may use in
// place of ask_user.
var questionTools = []string{ToolAskUser, "AskUserQuestion", "request_user_input"}

func isRunControl(name string) bool {
	return slices.ContainsFunc([]string{ToolAskUser, ToolSetPermissionMode, ToolSetModel}, func(control string) bool {
		return strings.EqualFold(control, name)
	})
}

func isQuestionTool(name string) bool {
	return slices.ContainsFunc(questionTools, func(tool string) bool { return strings.EqualFold(tool, name) })
}

func vocabularyQuestionTool(vocabulary []AgentTool) string {
	for _, tool := range vocabulary {
		if isQuestionTool(tool.Name) {
			return tool.Name
		}
	}
	return ""
}

// strictest is the tightest policy any of the names carries for the provider,
// or auto when none is set.
func (t Tools) strictest(p *ModelProvider, names ...string) ToolPolicy {
	out := ToolPolicyAuto
	for key, policy := range t {
		rule, inScope := providerScopedRule(p, key)
		if !inScope || !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, rule) }) {
			continue
		}
		if toolPolicyStrictness(policy) > toolPolicyStrictness(out) {
			out = policy
		}
	}
	return out
}

// AllowsQuestions reports whether the agent may ask a person questions.
func (t Tools) AllowsQuestions(p *ModelProvider) bool {
	return t.strictest(p, questionTools...) != ToolPolicyDeny
}

// AllowsPersonControl reports whether the person watching a run may use a
// control: ToolSetPermissionMode or ToolSetModel.
func (t Tools) AllowsPersonControl(p *ModelProvider, control string) bool {
	return t.strictest(p, control) != ToolPolicyDeny
}

// ClaudeDenyList is what a Claude transport refuses the agent: the tools the
// runtime's translation of these permissions denies, and the agent's own way
// into plan mode unless the permissions allow it.
func (t Tools) ClaudeDenyList(translated Tools) []string {
	deny := translated.DenyList()
	if t.strictest(Anthropic, ToolSetPermissionMode, enterPlanModeTool) != ToolPolicyAllow && !slices.Contains(deny, enterPlanModeTool) {
		deny = append(deny, enterPlanModeTool)
		slices.Sort(deny)
	}
	return deny
}
