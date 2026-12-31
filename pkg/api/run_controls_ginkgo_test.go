package api_test

import (
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("run controls in permissions.tools", func() {
	DescribeTable("questions are allowed unless a deny names them",
		func(tools api.Tools, provider *api.ModelProvider, want bool) {
			Expect(tools.AllowsQuestions(provider)).To(Equal(want))
		},
		Entry("unset", nil, api.OpenAI, true),
		Entry("ask", api.Tools{"ask_user": api.ToolPolicyAsk}, api.OpenAI, true),
		Entry("denied", api.Tools{"ask_user": api.ToolPolicyDeny}, api.OpenAI, false),
		Entry("denied by another agent's name", api.Tools{"AskUserQuestion": api.ToolPolicyDeny}, api.OpenAI, false),
		Entry("denied for another provider", api.Tools{"claude:ask_user": api.ToolPolicyDeny}, api.OpenAI, true),
	)

	DescribeTable("a person keeps a control unless it is denied",
		func(policy api.ToolPolicy, want bool) {
			tools := api.Tools{api.ToolSetModel: policy}
			Expect(tools.AllowsPersonControl(api.Anthropic, api.ToolSetModel)).To(Equal(want))
			Expect(tools.AllowsPersonControl(api.Anthropic, api.ToolSetPermissionMode)).To(BeTrue())
		},
		Entry("auto", api.ToolPolicyAuto, true),
		Entry("allow", api.ToolPolicyAllow, true),
		Entry("deny", api.ToolPolicyDeny, false),
	)

	DescribeTable("the agent enters plan mode by itself only when allowed",
		func(tools api.Tools, denied bool) {
			translated, warnings := tools.ForRuntime(api.Anthropic, api.ModeAgent)
			Expect(warnings).To(BeEmpty())
			Expect(tools.ClaudeDenyList(translated)).To(WithTransform(func(names []string) bool {
				for _, name := range names {
					if name == "EnterPlanMode" {
						return true
					}
				}
				return false
			}, Equal(denied)))
		},
		Entry("unset", nil, true),
		Entry("allowed", api.Tools{"set_permission_mode": api.ToolPolicyAllow}, false),
		Entry("allowed by its own name", api.Tools{"EnterPlanMode": api.ToolPolicyAllow}, false),
		Entry("denied", api.Tools{"set_permission_mode": api.ToolPolicyDeny}, true),
	)

	DescribeTable("every runtime takes them without a refusal or a warning",
		func(provider *api.ModelProvider, mode api.RuntimeMode) {
			for _, policy := range []api.ToolPolicy{api.ToolPolicyAsk, api.ToolPolicyAllow, api.ToolPolicyDeny} {
				tools := api.Tools{api.ToolAskUser: policy, api.ToolSetPermissionMode: policy, api.ToolSetModel: policy}
				Expect(api.RequireToolPolicySupport(provider, mode, api.Permissions{Tools: tools})).To(Succeed())
				translated, warnings := tools.ForRuntime(provider, mode)
				Expect(warnings).To(BeEmpty())
				Expect(translated.AllowList()).To(BeEmpty())
			}
		},
		Entry("claude agent", api.Anthropic, api.ModeAgent),
		Entry("claude api", api.Anthropic, api.ModeAPI),
		Entry("codex agent", api.OpenAI, api.ModeAgent),
		Entry("codex cli", api.OpenAI, api.ModeCLI),
	)

	It("denies Claude its own question tool", func() {
		translated, _ := api.Tools{"ask_user": api.ToolPolicyDeny}.ForRuntime(api.Anthropic, api.ModeAgent)
		Expect(translated.DenyList()).To(Equal([]string{"AskUserQuestion"}))
	})

	It("still refuses a deny Codex cannot enforce", func() {
		err := api.RequireToolPolicySupport(api.OpenAI, api.ModeAgent, api.Permissions{Tools: api.Tools{"web_search": api.ToolPolicyDeny}})
		Expect(err).To(MatchError(ContainSubstring("web_search")))
	})
})
