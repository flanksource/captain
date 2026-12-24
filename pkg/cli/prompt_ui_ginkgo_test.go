package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/rpc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
)

var _ = Describe("prompt run --ui flags", func() {
	newRoot := func() *cobra.Command {
		GinkgoHelper()
		RegisterPromptEntity()
		root := &cobra.Command{Use: "captain", SilenceErrors: true, SilenceUsage: true}
		clicky.GenerateCLI(root)
		Expect(AttachPromptInputFiles(root)).To(Succeed())
		Expect(AttachPromptUI(root, "test")).To(Succeed())
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		return root
	}

	DescribeTable("refuses what the page cannot honour, by name",
		func(message string, args ...string) {
			root := newRoot()
			root.SetArgs(append([]string{"prompt", "run"}, args...))
			Expect(root.Execute()).To(MatchError(ContainSubstring(message)))
		},
		Entry("an API key", "--api-key cannot be used with --ui", "--ui", "--api-key", "k"),
		Entry("batches", "--batch cannot be used with --ui", "--ui", "--batch", "2"),
		Entry("attachments", "--attach cannot be used with --ui", "--ui", "--attach", "a.png"),
		Entry("buffered output", "--no-stream cannot be used with --ui", "--ui", "--no-stream"),
		Entry("input files", "input files cannot be used with --ui", "--ui", "review", "a.go"),
		Entry("detaching without the page", "--detach requires --ui", "--detach"),
	)

	It("shows in help but not in the HTTP operation, which still takes the prompt id", func() {
		root := newRoot()
		run, _, err := root.Find([]string{"prompt", "run"})
		Expect(err).NotTo(HaveOccurred())
		Expect(run.LocalFlags().Lookup("ui")).NotTo(BeNil())

		openAPI := &rpc.OpenAPIConfig{Title: "captain", Version: "test"}
		server := rpc.NewSwaggerServer(&rpc.ServeConfig{Title: "captain", Version: "test",
			Executor: &rpc.ExecutorConfig{Enabled: true, SkipPreRun: true, PathPrefix: "/api/v1"}}, root, openAPI)
		spec, err := rpc.NewOpenAPIGenerator(openAPI).GenerateFromCobraWithConfig(root, server.ConverterConfig())
		Expect(err).NotTo(HaveOccurred())
		for _, path := range []string{"/api/v1/prompt/run", "/api/v1/prompt/render"} {
			Expect(spec.Paths[path]["post"].Parameters).To(ContainElement(And(HaveField("Name", "id"), HaveField("In", "query"))), path+" must take the prompt id")
		}
		data, err := spec.ToJSON()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("/api/v1/prompt/run"))
		Expect(string(data)).NotTo(ContainSubstring(`"detach"`))
		Expect(string(data)).NotTo(ContainSubstring(`"name": "ui"`))
	})
})

var _ = Describe("the run page's seed", func() {
	var (
		ctx  context.Context
		path string
	)
	BeforeEach(func() {
		ctx = context.Background()
		path = filepath.Join(GinkgoT().TempDir(), "review.prompt")
		Expect(os.WriteFile(path, []byte("---\nmodel: claude-sonnet-5\ninput:\n  schema:\n    target: string\n---\nReview {{target}}.\n"), 0o600)).To(Succeed())
	})

	It("carries the prompt, variables and runtime the flags named", func() {
		opts, err := actionFlagsToOptions(map[string]string{"var": "target=pkg/cli", "model": "opus", "effort": "high", "timeout": "5m", "preset": "fast", "multi-models": "cli:sonnet,cli:opus"})
		Expect(err).NotTo(HaveOccurred())
		seed, dirs, err := promptUISeedFor(ctx, path, opts, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(seed.Variables).To(Equal(map[string]any{"target": "pkg/cli"}))
		Expect(seed.Presets).To(Equal([]string{"fast"}))
		Expect(seed.Spec.Name).To(Equal("opus"))
		Expect(seed.Spec.Budget.Timeout).To(Equal("5m"))
		Expect(seed.Runtimes).To(HaveLen(2))

		// The server finds the prompt by the seed's id, given the folder.
		record, err := resolvePromptRecord(ContextWithPromptSources(ctx, PromptSources{Dirs: dirs}), promptRecordOptions{ID: seed.Prompt})
		Expect(err).NotTo(HaveOccurred())
		Expect(record.Rel).To(Equal("review.prompt"))
	})

	It("takes -p @file.prompt as that prompt, not as text", func() {
		opts, err := actionFlagsToOptions(map[string]string{"prompt": "@" + path})
		Expect(err).NotTo(HaveOccurred())
		seed, _, err := promptUISeedFor(ctx, "", opts, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(seed.Prompt).NotTo(BeEmpty())
		Expect(seed.Spec).To(BeNil())
	})

	It("refuses piped input the prompt would drop", func() {
		_, _, err := promptUISeedFor(ctx, path, AIPromptOptions{}, "a diff")
		Expect(err).To(MatchError(ContainSubstring("does not use {{input}}")))
		seed, _, err := promptUISeedFor(ctx, path, AIPromptOptions{Var: []string{"target=-"}}, "a diff")
		Expect(err).NotTo(HaveOccurred())
		Expect(seed.Variables).To(Equal(map[string]any{"target": "a diff"}))
	})

	It("starts empty when the command names nothing", func() {
		seed, dirs, err := promptUISeedFor(ctx, "", AIPromptOptions{}, "")
		Expect(err).NotTo(HaveOccurred())
		Expect(seed).To(Equal(PromptUISeed{Variables: map[string]any{}}))
		Expect(dirs).To(BeEmpty())
	})

	It("describes the directory as it is", func() {
		dir := GinkgoT().TempDir()
		place, _ := promptUIPlace(ctx, dir)
		Expect(place.GitUnavailable).To(Equal("Not a git repository"))
		runGitCommand(dir, "init", "-q", "-b", "main")
		place, _ = promptUIPlace(ctx, dir)
		Expect(place.GitUnavailable).To(Equal("This repository has no commits yet"))
		writeRunFile(dir, "a.txt", "a\n")
		runGitCommand(dir, "add", "a.txt")
		runGitCommand(dir, "commit", "-q", "-m", "seed")
		runGitCommand(dir, "branch", "feat/x")
		writeRunFile(dir, "a.txt", "b\n")
		writeRunFile(dir, "b.txt", "b\n")
		place, branches := promptUIPlace(ctx, dir)
		Expect(place).To(Equal(PromptUIPlace{Directory: dir, Branch: "main", Dirty: 2}))
		Expect(branches).To(ConsistOf("main", "feat/x"))
	})
})

var _ = Describe("the run page's result", func() {
	finished := func(runID string, summary PromptRunSummary, errMsg string) {
		stream := promptRuns.create(runID)
		DeferCleanup(promptRuns.remove, runID)
		stream.setRun(PromptRunFrame{RunID: runID})
		stream.publish(session.Message{ID: "1", Role: "assistant", Parts: []session.Part{{Type: session.PartText, Text: "first"}}})
		stream.publish(session.Message{ID: "2", Role: "assistant", Parts: []session.Part{{Type: session.PartText, Text: "All fixed."}}})
		stream.finish(&summary, errMsg)
	}

	It("is the agent's last message for a chat, whose summary has no text", func() {
		finished("ui-ok", PromptRunSummary{Success: true, CostUSD: 0.5}, "")
		result, err := awaitPromptUIResult(context.Background(), PromptRunResult{RunID: "ui-ok"})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(PromptRunResult{RunID: "ui-ok", Status: "completed", Text: "All fixed.", CostUSD: 0.5}))
	})

	It("is an error when the run failed", func() {
		finished("ui-bad", PromptRunSummary{Error: "usage limit"}, "usage limit")
		result, err := awaitPromptUIResult(context.Background(), PromptRunResult{RunID: "ui-bad"})
		Expect(err).To(MatchError(ContainSubstring("usage limit")))
		Expect(result.Status).To(Equal("failed"))
	})

	It("waits for every compared model and fails when one did", func() {
		finished("ui-a", PromptRunSummary{Success: true}, "")
		finished("ui-b", PromptRunSummary{Error: "boom"}, "boom")
		result, err := awaitPromptUIResult(context.Background(), PromptRunResult{BatchID: "b", Total: 2, Runs: []PromptRunItem{{RunID: "ui-a"}, {RunID: "ui-b"}}})
		Expect(err).To(MatchError(ContainSubstring("boom")))
		Expect([]int{result.Succeeded, result.Failed}).To(Equal([]int{1, 1}))
		Expect(result.Runs[0].Text).To(Equal("All fixed."))
	})
})

var _ = Describe("a prompt UI server", func() {
	It("reports launches made through its requests", func() {
		var launched []string
		server := &promptUIServer{onLaunch: func(handle PromptRunResult) { launched = append(launched, handle.RunID) }}
		handler := server.middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			observePromptLaunch(r.Context(), PromptRunResult{RunID: "r1"})
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
		Expect(launched).To(Equal([]string{"r1"}))
	})

	It("is idle only with no live run", func() {
		now := time.Now()
		server := &promptUIServer{lastSeen: now.Add(-promptUIIdleTimeout)}
		Expect(server.idle(now, now, 1)).To(BeFalse())
		Expect(server.idle(now, now, 0)).To(BeTrue())
		server.inFlight = 1
		Expect(server.idle(now, now, 0)).To(BeFalse())
		Expect(server.idle(now, now.Add(-promptUIMaxIdleAge), 0)).To(BeTrue())
		Expect(server.idle(now, now.Add(-promptUIMaxIdleAge), 1)).To(BeFalse())
	})

	It("never puts an API key in the seed", func() {
		opts, err := actionFlagsToOptions(map[string]string{"api-key": "secret-key", "model": "opus"})
		Expect(err).NotTo(HaveOccurred())
		seed, _, err := promptUISeedFor(context.Background(), "", opts, "")
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(seed)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("secret-key"))
	})
})
