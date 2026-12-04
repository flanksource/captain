package cli

import (
	"net/http"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("captain sessions answer", func() {
	DescribeTable("builds the decision its flags describe",
		func(opts SessionAnswerOptions, want api.ApprovalDecision) {
			Expect(opts.decision()).To(Equal(want))
		},
		Entry("a bare request is denied", SessionAnswerOptions{Message: "not on a friday"},
			api.ApprovalDecision{Message: "not on a friday"}),
		Entry("a denial can end the turn", SessionAnswerOptions{Message: "stop", Interrupt: true},
			api.ApprovalDecision{Message: "stop", Interrupt: true}),
		Entry("an approval can widen to the session", SessionAnswerOptions{Allow: true, Scope: "session"},
			api.ApprovalDecision{Allow: true, Scope: api.ApprovalScopeSession}),
		Entry("answers key on the question index, and a repeated index picks several options",
			SessionAnswerOptions{Allow: true, Answers: []string{"1=staging", "2=api", "2=web"}},
			api.ApprovalDecision{Allow: true, UpdatedInput: map[string]any{"answers": map[string]any{"1": "staging", "2": []string{"api", "web"}}}}),
		Entry("--input is an elicitation form's content",
			SessionAnswerOptions{Allow: true, Input: `{"tenant":"acme"}`},
			api.ApprovalDecision{Allow: true, UpdatedInput: map[string]any{"tenant": "acme"}}),
	)

	DescribeTable("refuses flags that cannot describe one decision",
		func(opts SessionAnswerOptions, want string) {
			_, err := opts.decision()
			Expect(err).To(MatchError(ContainSubstring(want)))
		},
		Entry("answers without --allow", SessionAnswerOptions{Answers: []string{"1=staging"}}, "add --allow"),
		Entry("both --answer and --input", SessionAnswerOptions{Allow: true, Answers: []string{"1=a"}, Input: `{}`}, "pass one"),
		Entry("an answer with no index", SessionAnswerOptions{Allow: true, Answers: []string{"staging"}}, "want INDEX=VALUE"),
		Entry("input that is not an object", SessionAnswerOptions{Allow: true, Input: `["acme"]`}, "JSON object"),
	)

	DescribeTable("maps the session's refusal onto the status a host acts on",
		func(err error, status int) {
			Expect(controlError(err)).To(BeAssignableToTypeOf(chatHTTPError{}))
			Expect(controlError(err).(chatHTTPError).status).To(Equal(status))
		},
		Entry("no live socket", control.ErrUnavailable, http.StatusConflict),
		Entry("no longer pending", &control.Error{Code: control.CodeNotPending}, http.StatusNotFound),
		Entry("a decision that does not fit", &control.Error{Code: control.CodeInvalid}, http.StatusUnprocessableEntity),
		Entry("the session failed it", &control.Error{Code: control.CodeFailed}, http.StatusBadGateway),
	)
})
