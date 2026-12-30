package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type modelSwitchProviderStub struct {
	permissionSwitchProviderStub
	models []string
}

func (p *modelSwitchProviderStub) SetModel(_ context.Context, model string) error {
	p.models = append(p.models, model)
	return nil
}

var _ = Describe("prompt chat model switch", func() {
	idleChat := func(tools api.Tools) (*chatSession, *modelSwitchProviderStub) {
		rendered := claudeAgentRender("")
		rendered.Model = "claude-opus-5-6"
		rendered.Input.Model = api.Model{Name: "claude-opus-5-6", Mode: api.ModeAgent, Provider: api.Anthropic, Effort: api.EffortHigh}
		rendered.Input.Permissions.Tools = tools
		chat := newChatSession("run-1", rendered, 0, newRunStream(), nil)
		provider := &modelSwitchProviderStub{permissionSwitchProviderStub: permissionSwitchProviderStub{runtime: api.RuntimeOf(api.Anthropic, api.ModeAgent)}}
		chat.provider = provider
		chat.state.Status = "idle"
		return chat, provider
	}

	It("moves the live run to another of its provider's models, for every later turn", func() {
		chat, provider := idleChat(nil)
		Expect(chat.state.Model).To(Equal("claude-opus-5-6"))
		Expect(chat.state.Capabilities.SetModel).To(BeTrue())

		response, err := chat.setModel(context.Background(), "claude-sonnet-5-6")

		Expect(err).NotTo(HaveOccurred())
		Expect(response).To(Equal(ChatModelResponse{RunID: "run-1", Model: "claude-sonnet-5-6"}))
		Expect(provider.models).To(Equal([]string{"claude-sonnet-5-6"}))
		Expect(chat.state.Model).To(Equal("claude-sonnet-5-6"))
		next := chat.followUpRequest(chat.rendered.Input, "next").Model
		Expect(next.Name).To(Equal("claude-sonnet-5-6"))
		Expect(next.Effort).To(Equal(api.EffortHigh))
	})

	DescribeTable("refuses a model the run cannot move to",
		func(model string, status int) {
			chat, provider := idleChat(nil)

			_, err := chat.setModel(context.Background(), model)

			Expect(chatErrorStatus(err)).To(Equal(status))
			Expect(provider.models).To(BeEmpty())
		},
		Entry("another provider's", "gpt-6.2-sol", http.StatusUnprocessableEntity),
		Entry("none", " ", http.StatusBadRequest),
	)

	DescribeTable("takes a control from the person when the tool permissions deny it",
		func(control string, change func(*chatSession) error) {
			chat, provider := idleChat(api.Tools{control: api.ToolPolicyDeny})
			chat.markRunning("")
			Expect(map[string]bool{
				api.ToolSetPermissionMode: chat.state.Capabilities.SetPermissionMode,
				api.ToolSetModel:          chat.state.Capabilities.SetModel,
			}).To(HaveKeyWithValue(control, false))

			err := change(chat)

			Expect(chatErrorStatus(err)).To(Equal(http.StatusForbidden))
			Expect(err).To(MatchError(ContainSubstring("tool permissions deny " + control)))
			Expect(provider.models).To(BeEmpty())
			Expect(provider.modes).To(BeEmpty())
		},
		Entry("model", api.ToolSetModel, func(c *chatSession) error {
			_, err := c.setModel(context.Background(), "claude-sonnet-5-6")
			return err
		}),
		Entry("permission mode", api.ToolSetPermissionMode, func(c *chatSession) error {
			_, err := c.setPermissionMode(context.Background(), api.PermissionPlan)
			return err
		}),
	)

	It("switches over HTTP", func() {
		chat, _ := idleChat(nil)
		broker := &chatBroker{byRun: map[string]*chatSession{"run-1": chat}}
		request := httptest.NewRequest(http.MethodPost, "/run-1/model", strings.NewReader(`{"model":"claude-sonnet-5-6"}`))
		request.SetPathValue("runId", "run-1")
		response := httptest.NewRecorder()

		handlePromptRunControl(broker, switchChatModel)(response, request)

		Expect(response.Code).To(Equal(http.StatusAccepted))
		Expect(response.Body.String()).To(MatchJSON(`{"runId":"run-1","model":"claude-sonnet-5-6"}`))
	})
})
