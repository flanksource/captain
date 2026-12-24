package aichat

import (
	"encoding/json"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("Send now", func() {
	ginkgo.It("skips only unfinished history on explicit submit without changing the thread", func() {
		var request ChatRequest
		Expect(json.Unmarshal([]byte(`{"trigger":"submit-message","sendNow":true,"messages":[{"id":"new","role":"user","parts":[{"type":"text","text":"Continue"}]}]}`), &request)).To(Succeed())
		pending := UIPart{Type: "tool-read", ToolCallID: "old", State: "input-available"}
		thread := &Thread{Messages: []UIMessage{
			{Role: "assistant", Parts: []UIPart{pending}},
			{Role: "assistant", Parts: []UIPart{pending, {Type: "text", Text: "Checking"}}},
		}}
		Expect(bindAuthoritativeHistory(&request, thread)).To(Succeed())
		messages, err := canonicalMessages(request, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(HaveLen(2))
		Expect(messages[0].Parts[0].Text).To(Equal("Checking"))
		Expect(messages[1].Parts[0].Text).To(Equal("Continue"))
		Expect(thread.Messages[0].Parts[0]).To(Equal(pending))
		request.SendNow = false
		_, err = canonicalMessages(request, nil)
		Expect(err).To(MatchError(ContainSubstring("is not terminal")))
		request.SendNow = true
		request.Messages[0].Parts[0].State = "approval-requested"
		_, err = canonicalMessages(request, nil)
		Expect(err).To(MatchError(ContainSubstring("approval-requested")))
	})
})
