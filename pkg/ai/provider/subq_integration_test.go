//go:build integration

package provider

import (
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/aimock/openaimock"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/credentials"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SubQ Claude Code", func() {
	It("runs Read through the local router and resumes the same session", func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		GinkgoT().Setenv("CLAUDE_CONFIG_DIR", dir)
		GinkgoT().Setenv("DISABLE_NON_ESSENTIAL_MODEL_CALLS", "1")
		scenario, err := aimock.Parse([]byte(`name: subq
openai:
  - match: {prompt_contains: "inspect the fixture"}
    respond:
      function_call:
        name: Read
        call_id: call_read
        arguments: {file_path: "missing-fixture.txt"}
      finish_reason: tool_calls
      usage: {input: 120, output: 45}
  - match: {tool_result_for: Read}
    respond:
      text: "fixture inspected"
      finish_reason: stop
      usage: {input: 200, output: 12}
  - match: {prompt_contains: "follow up"}
    respond:
      text: "resumed"
      finish_reason: stop
      usage: {input: 220, output: 8}
`))
		Expect(err).NotTo(HaveOccurred())
		upstream, err := openaimock.Start(openaimock.Options{Scenario: scenario})
		Expect(err).NotTo(HaveOccurred())
		defer upstream.Close()
		GinkgoT().Setenv("SUBQ_API_KEY", "")
		credentials.SetPathForTesting(filepath.Join(dir, "vault"))
		DeferCleanup(credentials.SetPathForTesting, "")
		vault, err := credentials.DefaultVault()
		Expect(err).NotTo(HaveOccurred())
		Expect(vault.Set("subq", aimock.DummyKey)).To(Succeed())
		p, err := api.NewProvider(api.Config{Model: api.Model{Name: "cli:subq:max"}, APIURL: upstream.APIURL()})
		Expect(err).NotTo(HaveOccurred())
		req := api.Spec{Prompt: api.Prompt{User: "inspect the fixture"}, Memory: api.Memory{Bare: true}, Permissions: api.Permissions{MCP: api.MCP{Disabled: true}, Tools: api.Tools{"Read": api.ToolPolicyAllow}}}
		req.SetCwd(dir)
		resp, err := p.Execute(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Text).To(ContainSubstring("fixture inspected"))
		Expect(resp.Runtime.Provider).To(Equal("subq"))
		Expect(resp.Usage.InputTokens).To(Equal(320))
		Expect(resp.Usage.OutputTokens).To(Equal(57))
		Expect(resp.CostUSD).To(BeNumerically("~", 0.0000605, 1e-10))
		raw, ok := resp.Raw.(map[string]any)
		Expect(ok).To(BeTrue())
		req.SessionID, _ = raw["session_id"].(string)
		Expect(req.SessionID).NotTo(BeEmpty())
		req.Prompt.User = "follow up"
		resp, err = p.Execute(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Text).To(ContainSubstring("resumed"))
		Expect(upstream.Requests()).To(HaveLen(3))
		for _, r := range upstream.Requests() {
			Expect(r.Model).To(Equal("subq-savant-latest"))
		}
	}, SpecTimeout(60*time.Second))
})
