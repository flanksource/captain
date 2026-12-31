package ai

import (
	"fmt"

	"github.com/flanksource/captain/pkg/api"
)

// QuestionChannel is how a run's agent can reach a person.
type QuestionChannel struct {
	// Native is the runtime's own question tool, usable when NativeAvailable.
	Native          string
	NativeAvailable bool
	// Tools are the run's caller tools. One that asks a person replaces Native.
	Tools []api.ToolDefinition
	// CallerApprovalAvailable includes approvals handled by an external endpoint.
	CallerApprovalAvailable bool
}

func (c QuestionChannel) tool() string {
	for _, tool := range c.Tools {
		if tool.AsksUser && (!tool.NeedsApproval() || c.CallerApprovalAvailable) {
			return tool.Name
		}
	}
	if c.NativeAvailable {
		return c.Native
	}
	return ""
}

// QuestionInstructions describes the answer channel the host actually provides.
func QuestionInstructions(channel QuestionChannel) string {
	if tool := channel.tool(); tool != "" {
		return fmt.Sprintf("When clarification is required, use %s and wait for the answer before continuing. Do not ask clarification questions in your final response or end the turn while waiting for an answer.", tool)
	}
	return "Do not ask clarification questions. This run cannot receive answers through a native question tool. Complete the requested work independently using the available evidence and authorized scope. If a required decision cannot be resolved, report the blocker in your final response instead of asking a question or claiming completion."
}
