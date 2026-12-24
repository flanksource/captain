package session

import (
	"strings"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("Codex script completion", func() {
	ginkgo.It("closes every invocation only when the script returns and assigns its output once", func() {
		const call = `{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"script","input":"await tools.mcp__captain__SessionTitle({aiTitle:'Check task'}); await tools.mcp__captain__todo_get({id:'task'}); await tools.exec_command({cmd:'pwd'})"}}`
		const result = `{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"script","output":"/repo"}}`
		for _, completed := range []bool{false, true} {
			stream, state := call, ToolStateInputAvailable
			if completed {
				stream, state = call+"\n"+result, ToolStateOutputAvailable
			}
			uses, err := history.ExtractCodexToolUsesFromReader(strings.NewReader(stream))
			Expect(err).NotTo(HaveOccurred())
			Expect(uses).To(HaveLen(3))
			for i, use := range uses {
				part := codexUseToMessage(use).Parts[0]
				Expect(part.State).To(Equal(state), "tool %s", use.Tool)
				if completed && i == 2 {
					Expect(string(part.Output)).To(Equal(`"/repo"`))
				} else {
					Expect(part.Output).To(BeEmpty())
				}
			}
		}
	})
})
