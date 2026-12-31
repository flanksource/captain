package aichat

import (
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("a chat's question tool", func() {
	DescribeTable("follows the chat's tool permissions",
		func(tools api.Tools, offered bool) {
			service := NewService(ServiceOptions{
				Threads: FixedThreadStore(NewMemoryThreadStore()), Authority: &DatabaseExecutionAuthority{},
			})
			spec := api.Spec{Model: api.Model{Provider: api.OpenAI}, Permissions: api.Permissions{Tools: tools}}

			var names []string
			for _, tool := range service.conversationTools("thread-1", []api.ToolDefinition{{Name: "search"}}, spec, "") {
				names = append(names, tool.Name)
			}

			Expect(names).NotTo(BeEmpty())
			if offered {
				Expect(names).To(ContainElement(AskUserToolName))
			} else {
				Expect(names).NotTo(ContainElement(AskUserToolName))
			}
		},
		Entry("unset", nil, true),
		Entry("denied", api.Tools{api.ToolAskUser: api.ToolPolicyDeny}, false),
		Entry("denied for another provider", api.Tools{"claude:ask_user": api.ToolPolicyDeny}, true),
	)
})
