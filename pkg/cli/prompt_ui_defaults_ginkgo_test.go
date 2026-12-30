package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("the run page's configured defaults", func() {
	const configured = `ai:
  defaultProvider: openai
  permissionMode: auto
  providers:
    openai: {mode: agent, model: gpt-6.2-sol, reasoningEffort: xhigh}
    anthropic: {mode: agent, model: claude-sonnet-5, reasoningEffort: high}
`
	var dir, configPath string
	configure := func(yaml string) {
		GinkgoHelper()
		Expect(os.WriteFile(configPath, []byte(yaml), 0o600)).To(Succeed())
	}
	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		configPath = filepath.Join(dir, ".captain.yaml")
		captainconfig.SetPathForTesting(configPath)
		DeferCleanup(captainconfig.SetPathForTesting, "")
		configure(configured)
	})

	request := func(prompt, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		target := "/api/captain/prompt/ui/defaults?" + url.Values{"prompt": {prompt}}.Encode()
		handlePromptUIDefaults(dir)(response, httptest.NewRequest(http.MethodPost, target, strings.NewReader(body)))
		return response
	}
	defaults := func(prompt, body string) PromptUIDefaults {
		GinkgoHelper()
		response := request(prompt, body)
		Expect(response.Code).To(Equal(http.StatusOK), response.Body.String())
		var out PromptUIDefaults
		Expect(json.Unmarshal(response.Body.Bytes(), &out)).To(Succeed())
		return out
	}
	savedPrompt := func(frontmatter string) string {
		GinkgoHelper()
		path := filepath.Join(dir, "review.prompt")
		Expect(os.WriteFile(path, []byte("---\n"+frontmatter+"\n---\nReview it.\n"), 0o600)).To(Succeed())
		return path
	}

	It("are what captain configure saved for a one-off prompt", func() {
		out := defaults("", `{}`)
		Expect(out.MissingModel).To(BeFalse())
		spec := out.Resolution.Spec
		Expect([]any{spec.Name, spec.Mode, spec.Effort, spec.Permissions.Mode}).To(Equal(
			[]any{"gpt-6.2-sol", api.ModeAgent, api.EffortXHigh, api.PermissionAuto}))
	})

	It("follow the model a flag or an edit chose to its provider's settings", func() {
		spec := defaults("", `{"spec":{"model":"claude-sonnet-5"}}`).Resolution.Spec
		Expect([]any{spec.Name, spec.Mode, spec.Effort}).To(Equal([]any{"claude-sonnet-5", api.ModeAgent, api.EffortHigh}))
	})

	It("sit beneath what a saved prompt declares", func() {
		spec := defaults(savedPrompt("model: claude-sonnet-5\neffort: low"), `{}`).Resolution.Spec
		Expect([]any{spec.Name, spec.Mode, spec.Effort}).To(Equal([]any{"claude-sonnet-5", api.ModeAgent, api.EffortLow}))
	})

	It("are read again on each request", func() {
		Expect(defaults("", `{}`).Resolution.Spec.Name).To(Equal("gpt-6.2-sol"))
		configure(strings.Replace(configured, "defaultProvider: openai", "defaultProvider: anthropic", 1))
		Expect(defaults("", `{}`).Resolution.Spec.Name).To(Equal("claude-sonnet-5"))
	})

	It("say so when no model is configured, except for a prompt that only verifies", func() {
		configure("")
		Expect(defaults("", `{}`)).To(And(HaveField("MissingModel", true), HaveField("VerifyOnly", false)))
		verifyOnly := filepath.Join(dir, "check.prompt")
		Expect(os.WriteFile(verifyOnly, []byte("---\nworkflow:\n  verify:\n    commands: [\"true\"]\n---\n"), 0o600)).To(Succeed())
		Expect(defaults(verifyOnly, `{}`)).To(And(HaveField("MissingModel", false), HaveField("VerifyOnly", true)))
	})

	It("say when the agent could not ask the person questions", func() {
		Expect(defaults("", `{}`).CannotAsk).To(BeEmpty())
		Expect(defaults("", `{"spec":{"mode":"api"}}`).CannotAsk).To(ContainSubstring("api mode"))
		Expect(defaults("", `{"spec":{"permissions":{"tools":{"ask_user":"deny"}}}}`).CannotAsk).To(ContainSubstring("tool permissions"))
	})

	It("run no input hook of the prompt", func() {
		marker := filepath.Join(dir, "ran")
		defaults(savedPrompt("input:\n  hooks:\n    - run: touch "+marker), `{}`)
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("leave the prompt's text out", func() {
		Expect(defaults(savedPrompt("model: claude-sonnet-5"), `{}`).Resolution.Spec.Prompt.User).To(BeEmpty())
		Expect(request(savedPrompt("model: claude-sonnet-5"), `{}`).Body.String()).NotTo(ContainSubstring("Review it."))
	})

	It("match what the same run in the terminal resolves", func() {
		page := defaults("", `{}`).Resolution.Spec
		terminal, err := renderPromptCLI(context.Background(), "", AIPromptOptions{Prompt: "hello"}, "", "")
		Expect(err).NotTo(HaveOccurred())
		Expect([]any{page.Name, page.Mode, page.Effort, page.Permissions.Mode, page.Budget}).To(Equal(
			[]any{terminal.Input.Name, terminal.Input.Mode, terminal.Input.Effort, terminal.Input.Permissions.Mode, terminal.Input.Budget}))
	})

	It("answer an unknown prompt with an error", func() {
		Expect(request("nope", `{}`).Code).To(Equal(http.StatusUnprocessableEntity))
	})
})
