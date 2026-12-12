package api

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Spec mcp catalog selection", func() {
	const source = `
mcp:
  gavel:
    set: {cwd: /src}
    tools:
      pr_status: allow
      pr_auto_merge: {tool: pr_merge, set: {auto: true}, permission: allow, description: Enable auto-merge}
`
	want := map[string]PromptMCP{"gavel": {
		Set: map[string]any{"cwd": "/src"},
		Tools: map[string]PromptMCPTool{
			"pr_status":     {Permission: ToolPolicyAllow},
			"pr_auto_merge": {Tool: "pr_merge", Set: map[string]any{"auto": true}, Permission: ToolPolicyAllow, Description: "Enable auto-merge"},
		},
	}}

	It("decodes bare policies and aliases from YAML and round-trips them through JSON unchanged", func() {
		var spec Spec
		Expect(yaml.Unmarshal([]byte(source), &spec)).To(Succeed())
		Expect(spec.MCP).To(Equal(want))

		encoded, err := json.Marshal(spec)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(encoded)).To(ContainSubstring(`"pr_status":"allow"`))
		var decoded Spec
		Expect(json.Unmarshal(encoded, &decoded)).To(Succeed())
		Expect(decoded.MCP).To(Equal(want))
	})

	It("lets a later layer restate one catalog's allowlist whole while keeping the other catalogs", func() {
		var base Spec
		Expect(yaml.Unmarshal([]byte(source), &base)).To(Succeed())
		base.MCP["docs"] = PromptMCP{Tools: map[string]PromptMCPTool{"search": {Permission: ToolPolicyAllow}}}
		restated := PromptMCP{Tools: map[string]PromptMCPTool{"pr_merge": {Permission: ToolPolicyAsk}}}

		merged := base.Merge(Spec{MCP: map[string]PromptMCP{"gavel": restated}})

		Expect(merged.MCP).To(Equal(map[string]PromptMCP{"gavel": restated, "docs": base.MCP["docs"]}))
	})
})
