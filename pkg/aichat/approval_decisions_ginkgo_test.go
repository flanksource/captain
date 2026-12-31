package aichat

import (
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Approval continuation", func() {
	It("ignores an earlier ask_user when only an account edit is pending", func() {
		state := api.ToolApprovalState{Calls: []api.ToolApprovalCall{
			{Request: api.ToolApprovalRequest{ToolCallID: "asked", Tool: AskUserToolName}, Result: &api.ToolResult{ToolCallID: "asked"}},
			{Request: api.ToolApprovalRequest{ToolCallID: "edit", Tool: "account_edit"}},
		}}
		requests := []database.TurnRequest{
			{ToolCallID: "asked", State: database.TurnRequestStateApproved, Request: map[string]any{"tool": AskUserToolName, "kind": "question"}},
			{ToolCallID: "edit", State: database.TurnRequestStateApproved, Request: map[string]any{"tool": "account_edit"}},
		}
		var continuation ApprovalContinuation
		decisions, err := continuation.approvalDecisions(state, requests)
		Expect(err).NotTo(HaveOccurred())
		Expect(decisions).To(ConsistOf(HaveField("ToolCallID", "edit")))
		Expect(continuation.pendingAskUser).To(BeEmpty())
	})
})
