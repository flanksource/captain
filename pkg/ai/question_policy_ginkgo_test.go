package ai_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
)

var _ = Describe("QuestionInstructions", func() {
	hostTools := []api.ToolDefinition{{Name: "todo_get"}, {Name: "todo_ask", AsksUser: true}}

	It("names the caller's question tool even when the native one is unavailable", func() {
		instructions := ai.QuestionInstructions(ai.QuestionChannel{Native: "AskUserQuestion", Tools: hostTools})

		Expect(instructions).To(ContainSubstring("use todo_ask and wait for the answer"))
		Expect(instructions).NotTo(ContainSubstring("This run cannot receive answers"))
	})

	It("prefers the caller's question tool over the native one", func() {
		instructions := ai.QuestionInstructions(ai.QuestionChannel{Native: "AskUserQuestion", NativeAvailable: true, Tools: hostTools})

		Expect(instructions).To(ContainSubstring("todo_ask"))
		Expect(instructions).NotTo(ContainSubstring("AskUserQuestion"))
	})

	It("uses the native tool when the caller supplies none", func() {
		Expect(ai.QuestionInstructions(ai.QuestionChannel{Native: "AskUserQuestion", NativeAvailable: true, Tools: hostTools[:1]})).
			To(ContainSubstring("use AskUserQuestion and wait for the answer"))
	})

	It("forbids questions only when nobody can answer one", func() {
		Expect(ai.QuestionInstructions(ai.QuestionChannel{Native: "AskUserQuestion", Tools: hostTools[:1]})).
			To(HavePrefix("Do not ask clarification questions. This run cannot receive answers"))
	})
})
