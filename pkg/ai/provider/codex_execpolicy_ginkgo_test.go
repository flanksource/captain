package provider

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex command prefix denies", func() {
	var req ai.Request
	var user string
	BeforeEach(func() {
		root := GinkgoT().TempDir()
		user = filepath.Join(root, "codex")
		GinkgoT().Setenv("CODEX_HOME", user)
		GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
		Expect(os.MkdirAll(filepath.Join(user, "rules"), 0o700)).To(Succeed())
		req = ai.Request{
			Model:  api.Model{Name: "gpt-6.3-astra", Provider: api.OpenAI, Mode: api.ModeAgent},
			Prompt: api.Prompt{User: "Recover the rebase"},
			Permissions: api.Permissions{Mode: api.PermissionAcceptEdits, Tools: api.Tools{
				"Read": api.ToolPolicyAllow, "Edit": api.ToolPolicyAllow,
				"Bash(git rebase --continue:*)": api.ToolPolicyAllow,
				"Bash(git push:*)":              api.ToolPolicyDeny,
				"Bash(git rebase --abort:*)":    api.ToolPolicyDeny,
				"Bash(git stash drop:*)":        api.ToolPolicyDeny,
				"claude:Bash(git add:*)":        api.ToolPolicyDeny,
			}},
		}
	})

	It("reports a missing CLI when checking a prefix deny", func(ctx SpecContext) {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		server, err := NewCodexAppServer(ai.Config{})
		Expect(err).NotTo(HaveOccurred())
		_, err = server.ExecuteStream(ctx, req)
		Expect(err).To(MatchError(ai.ErrCLINotFound))
	})

	It("accepts the rebase policy and starts a workspace-write turn with native forbidden rules", func() {
		warnings, err := api.ValidateRuntimeSpec(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(warnings).To(BeEmpty())
		home, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(home).NotTo(BeEmpty())
		Expect(home).NotTo(Equal(user))
		Expect(newCodexAppServerProcess(ai.Config{}, home).Env).To(HaveKeyWithValue("CODEX_HOME", home))
		Expect(os.ReadFile(filepath.Join(home, "rules", "captain.rules"))).To(Equal([]byte(strings.Join([]string{
			`prefix_rule(pattern=["git","push"], decision="forbidden")`,
			`prefix_rule(pattern=["git","rebase","--abort"], decision="forbidden")`,
			`prefix_rule(pattern=["git","stash","drop"], decision="forbidden")`,
		}, "\n") + "\n")))
		Expect(os.ReadDir(filepath.Join(user, "rules"))).To(BeEmpty())
		turn, err := buildTurnStartParams(req.Model.Name, req, "thread-1", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(turn["sandboxPolicy"]).To(HaveKeyWithValue("type", "workspaceWrite"))
	})

	It("isolates distinct policies and keeps the same home across turns", func() {
		first, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(codexRunHome(req)).To(Equal(first))
		req.Permissions.Tools["openai:Bash(git commit:*)"] = api.ToolPolicyDeny
		second, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).NotTo(Equal(first))
		Expect(os.ReadFile(filepath.Join(second, "rules", "captain.rules"))).To(ContainSubstring(`["git","commit"]`))
	})

	It("preserves existing restrictions and refuses a changed policy snapshot", func() {
		userRule := []byte(`prefix_rule(pattern=["git","fetch"], decision="forbidden")`)
		Expect(os.WriteFile(filepath.Join(user, "rules", "captain.rules"), userRule, 0o600)).To(Succeed())
		home, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(filepath.Join(home, "rules", "user-captain.rules"))).To(Equal(userRule))
		Expect(os.Readlink(filepath.Join(home, "sessions"))).To(Equal(filepath.Join(user, "sessions")))
		Expect(os.WriteFile(filepath.Join(home, "rules", "captain.rules"), nil, 0o600)).To(Succeed())
		_, err = codexRunHome(req)
		Expect(err).To(MatchError(ContainSubstring("has changed")))
	})

	DescribeTable("still refuses unsupported policies alongside a prefix", func(rule string) {
		req.Permissions.Tools[rule] = api.ToolPolicyDeny
		_, err := api.ValidateRuntimeSpec(req)
		Expect(err).To(MatchError(ContainSubstring(rule)))
	},
		Entry("whole shell", "Bash"),
		Entry("wildcard", "Bash(git * --force:*)"),
		Entry("exact match", "Bash(git push)"),
		Entry("compound command", "Bash(git push | cat:*)"),
		Entry("native tool", "exec_command"),
	)

	It("rejects a fallback without native prefix enforcement", func() {
		fallback := req.Model
		fallback.Mode = api.ModeCLI
		req.Fallbacks = []api.Model{fallback}
		_, err := api.ValidateRuntimeSpec(req)
		Expect(err).To(MatchError(ContainSubstring("openai cli cannot enforce")))
	})
})
