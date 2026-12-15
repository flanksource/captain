package provider

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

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
		GinkgoT().Setenv("CODEX_SQLITE_HOME", "")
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
		Expect(home.Path).NotTo(BeEmpty())
		Expect(home.Path).NotTo(Equal(user))
		Expect(newCodexAppServerProcess(ai.Config{}, home).Env).To(HaveKeyWithValue("CODEX_HOME", home.Path))
		Expect(newCodexAppServerProcess(ai.Config{}, home).Env).To(HaveKeyWithValue("CODEX_SQLITE_HOME", user))
		Expect(os.ReadFile(filepath.Join(home.Path, "rules", "captain.rules"))).To(Equal([]byte(strings.Join([]string{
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
		Expect(os.ReadFile(filepath.Join(second.Path, "rules", "captain.rules"))).To(ContainSubstring(`["git","commit"]`))
	})

	It("normalizes bare options and keeps ephemeral infrastructure separate", func() {
		shared, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Readlink(filepath.Join(shared.Path, "memories"))).To(Equal(filepath.Join(user, "memories")))
		req.Memory.Bare = true
		isolated, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(isolated.Path).NotTo(Equal(shared.Path))
		Expect(isolated.SQLite).To(Equal(isolated.Path))
		for _, name := range []string{"sessions", "memories", "skills", "config.toml", "hooks.json", "AGENTS.md"} {
			_, err := os.Lstat(filepath.Join(isolated.Path, name))
			Expect(os.IsNotExist(err)).To(BeTrue(), name)
		}
		Expect(newCodexAppServerProcess(ai.Config{}, isolated).Args).To(ContainElements("memories.use_memories=false", "memories.generate_memories=false", "features.hooks=false", "skills.include_instructions=false", "project_doc_max_bytes=0"))
		req.Memory = api.Memory{SkipProject: true, SkipUser: true, SkipHooks: true, SkipMemory: true, SkipSkills: true}
		req.Model.Name = "another-model"
		req.SetCwd(GinkgoT().TempDir())
		Expect(codexRunHome(req)).To(Equal(isolated))
	})

	It("resumes the requested transcript without indexing the full history when memory is off", func() {
		req.Memory.SkipMemory = true
		req.SessionID = "session-one"
		dir := filepath.Join(user, "sessions", "2026", "01", "02")
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		path := filepath.Join(dir, "rollout-2026-01-02T10-00-00-session-one.jsonl")
		Expect(os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"session-one"}}`), 0600)).To(Succeed())
		home, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(home.SQLite).To(Equal(home.Path))
		params, err := buildResumeParams(req, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(params).To(HaveKeyWithValue("path", path))
	})

	DescribeTable("applies individual exclusions without disabling the other sources", func(m api.Memory, omit, keep string) {
		for _, file := range []string{"AGENTS.md", "hooks.json", "config.toml"} {
			Expect(os.WriteFile(filepath.Join(user, file), nil, 0600)).To(Succeed())
		}
		req.Memory = m
		home, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		_, err = os.Lstat(filepath.Join(home.Path, omit))
		Expect(os.IsNotExist(err)).To(BeTrue())
		Expect(os.Readlink(filepath.Join(home.Path, keep))).To(Equal(filepath.Join(user, keep)))
	},
		Entry("user", api.Memory{SkipUser: true}, "config.toml", "hooks.json"),
		Entry("skills", api.Memory{SkipSkills: true}, "skills", "memories"),
		Entry("hooks", api.Memory{SkipHooks: true}, "hooks.json", "skills"),
		Entry("memory", api.Memory{SkipMemory: true}, "memories", "config.toml"),
	)

	It("refuses to silently load project settings when excluded", func() {
		dir := GinkgoT().TempDir()
		req.SetCwd(dir)
		req.Memory.SkipProject = true
		Expect(os.Mkdir(filepath.Join(dir, ".codex"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, ".codex", "config.toml"), nil, 0600)).To(Succeed())
		_, err := codexRunHome(req)
		Expect(err).To(MatchError(ContainSubstring("memory.skipProject")))
	})

	It("reuses the same files across runs and respects explicit SQLite storage", func() {
		db := GinkgoT().TempDir()
		GinkgoT().Setenv("CODEX_SQLITE_HOME", db)
		first, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(first.SQLite).To(Equal(db))
		rule := filepath.Join(first.Path, "rules", "captain.rules")
		info, err := os.Stat(rule)
		Expect(err).NotTo(HaveOccurred())
		req.Permissions.Tools["openai:Bash(git push:*)"] = api.ToolPolicyDeny
		Expect(codexRunHome(req)).To(Equal(first))
		next, err := os.Stat(rule)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.SameFile(info, next)).To(BeTrue())
	})

	if source := os.Getenv("CAPTAIN_TEST_CODEX_HISTORY"); source != "" {
		It("initializes cold and warm policy homes against indexed Codex history", func() {
			Expect(os.Symlink(filepath.Join(source, "sessions"), filepath.Join(user, "sessions"))).To(Succeed())
			db := filepath.Join(user, "state_5.sqlite")
			output, err := exec.Command("sqlite3", "-readonly", filepath.Join(source, "state_5.sqlite"), ".backup "+db).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
			Expect(os.WriteFile(filepath.Join(user, "config.toml"), []byte("[features]\nmemories = false\n"), 0600)).To(Succeed())
			for _, phase := range []string{"cold", "warm"} {
				home, err := codexRunHome(req)
				Expect(err).NotTo(HaveOccurred())
				server, err := NewCodexAppServer(ai.Config{})
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(server.Close)
				start := time.Now()
				Expect(server.ensureStarted(context.Background(), home)).To(Succeed())
				GinkgoWriter.Printf("%s handshake %s\n", phase, time.Since(start))
				Expect(server.Close()).To(Succeed())
				Expect(filepath.Join(home.Path, "state_5.sqlite")).NotTo(BeAnExistingFile())
			}
		})
	}

	It("preserves existing restrictions and refuses a changed policy snapshot", func() {
		userRule := []byte(`prefix_rule(pattern=["git","fetch"], decision="forbidden")`)
		Expect(os.WriteFile(filepath.Join(user, "rules", "captain.rules"), userRule, 0o600)).To(Succeed())
		home, err := codexRunHome(req)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(filepath.Join(home.Path, "rules", "user-captain.rules"))).To(Equal(userRule))
		Expect(os.Readlink(filepath.Join(home.Path, "sessions"))).To(Equal(filepath.Join(user, "sessions")))
		Expect(os.WriteFile(filepath.Join(home.Path, "rules", "captain.rules"), nil, 0o600)).To(Succeed())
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
