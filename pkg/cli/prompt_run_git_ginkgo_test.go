package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/shell"
	"github.com/flanksource/commons-db/workspace"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func runGitCommand(dir string, args ...string) string {
	GinkgoHelper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	Expect(err).NotTo(HaveOccurred(), string(out))
	return strings.TrimSpace(string(out))
}

func writeRunFile(dir, name, content string) {
	GinkgoHelper()
	Expect(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600)).To(Succeed())
}

var _ = Describe("a run's git view", func() {
	var (
		ctx    context.Context
		repo   string
		broker *runBroker
		server *httptest.Server
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		repo, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		runGitCommand(repo, "init", "-q", "-b", "main")
		writeRunFile(repo, "a.txt", "one\ntwo\nthree\n")
		runGitCommand(repo, "add", "a.txt")
		runGitCommand(repo, "commit", "-q", "-m", "seed")

		broker = &runBroker{runs: map[string]*runStream{}}
		broker.enableGit()
		mux := http.NewServeMux()
		mux.Handle("GET /{runId}/git", handlePromptRunGit(broker))
		mux.Handle("GET /{runId}/git/diff", handlePromptRunGitDiff(broker))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	start := func(runID string, run preparedRun) *runStream {
		GinkgoHelper()
		stream := broker.create(runID)
		stream.setRun(PromptRunFrame{RunID: runID, Status: "running"})
		stream.trackWorkspace(ctx, run)
		return stream
	}
	get := func(path string, into any) int {
		GinkgoHelper()
		resp, err := http.Get(server.URL + path)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		if resp.StatusCode == http.StatusOK {
			Expect(json.Unmarshal(body, into)).To(Succeed())
		}
		return resp.StatusCode
	}

	It("separates the run's changes from what the checkout already had", func() {
		writeRunFile(repo, "a.txt", "ONE\ntwo\nthree\n")
		before := []string{runGitCommand(repo, "rev-parse", "HEAD"), runGitCommand(repo, "status", "--porcelain")}
		stream := start("dirty", preparedRun{Cwd: repo})
		Expect([]string{runGitCommand(repo, "rev-parse", "HEAD"), runGitCommand(repo, "status", "--porcelain")}).To(Equal(before))
		Expect(stream.workspace).To(HaveValue(Equal(RunWorkspaceFrame{Directory: repo, Branch: "main", Base: before[0]})))

		writeRunFile(repo, "a.txt", "ONE\ntwo\nTHREE\n")
		var view RunGitView
		Expect(get("/dirty/git", &view)).To(Equal(http.StatusOK))
		Expect(view).To(Equal(RunGitView{
			Changed: []RunGitFile{{Path: "a.txt", Status: "modified", Additions: 1, Deletions: 1}},
			Commits: []RunGitCommit{},
			Earlier: []RunGitFile{{Path: "a.txt", Status: "modified", Additions: 1, Deletions: 1}},
		}))
		var diff RunGitDiff
		Expect(get("/dirty/git/diff?path=a.txt", &diff)).To(Equal(http.StatusOK))
		Expect(diff.Diff).To(And(ContainSubstring("+THREE"), Not(ContainSubstring("+ONE"))))
	})

	It("lists the commits made during the run and serves their patches", func() {
		start("commits", preparedRun{Cwd: repo})
		writeRunFile(repo, "b.txt", "new\n")
		runGitCommand(repo, "add", "b.txt")
		runGitCommand(repo, "commit", "-q", "-m", "add b")

		var view RunGitView
		Expect(get("/commits/git", &view)).To(Equal(http.StatusOK))
		Expect(view.Commits).To(HaveExactElements(HaveField("Title", "add b")))
		var diff RunGitDiff
		Expect(get("/commits/git/diff?commit="+view.Commits[0].SHA, &diff)).To(Equal(http.StatusOK))
		Expect(diff.Diff).To(ContainSubstring("+new"))
	})

	It("refuses a path or commit the run did not touch", func() {
		start("refused", preparedRun{Cwd: repo})
		var diff RunGitDiff
		for _, query := range []string{"path=a.txt", "path=" + url.QueryEscape("../secret"), "commit=" + runGitCommand(repo, "rev-parse", "HEAD")} {
			Expect(get("/refused/git/diff?"+query, &diff)).To(Equal(http.StatusNotFound), query)
		}
		Expect(get("/refused/git/diff", &diff)).To(Equal(http.StatusBadRequest))
	})

	It("does not credit work copied into a new worktree to the agent, and outlives the worktree", func() {
		writeRunFile(repo, "a.txt", "ONE\ntwo\nthree\n")
		ws, err := workspace.Prepare(dbcontext.New(), workspace.Options{Source: repo, Kind: workspace.KindDirty, BaseDir: GinkgoT().TempDir()})
		Expect(err).NotTo(HaveOccurred())
		stream := start("worktree", preparedRun{Cwd: ws.Dir, Workspace: ws, Checkout: &shell.Checkout{
			Worktree: &shell.Worktree{Mode: shell.WorktreeNew, Base: "main", Keep: true},
		}})
		Expect(stream.workspace.Worktree).To(HaveValue(Equal(RunWorktreeFrame{Path: ws.Dir, Kept: true})))
		Expect(stream.workspace.BaseBranch).To(Equal("main"))

		writeRunFile(ws.Dir, "agent.txt", "x\n")
		want := RunGitView{Changed: []RunGitFile{{Path: "agent.txt", Status: "added", Additions: 1}}, Commits: []RunGitCommit{}, Earlier: []RunGitFile{}}
		var view RunGitView
		Expect(get("/worktree/git", &view)).To(Equal(http.StatusOK))
		Expect(view).To(Equal(want))

		Expect(ws.Release()).To(Succeed())
		var after RunGitView
		Expect(get("/worktree/git", &after)).To(Equal(http.StatusOK))
		Expect(after).To(Equal(want))
		Expect(get("/worktree/git/diff?path=agent.txt", &RunGitDiff{})).To(Equal(http.StatusGone))
		Expect(broker.dropSnapshots(ctx)).To(Succeed())
		Expect(runGitCommand(repo, "for-each-ref", "refs/snapshots")).To(BeEmpty())
	})

	It("marks runs that share a tree at the same time as combined", func() {
		first := start("first", preparedRun{Cwd: repo})
		var view RunGitView
		Expect(get("/first/git", &view)).To(Equal(http.StatusOK))
		Expect(view.Combined).To(BeFalse())
		first.complete(PromptRunSummary{Success: true})
		start("later", preparedRun{Cwd: repo})
		start("beside", preparedRun{Cwd: repo})
		Expect(broker.sharesTree(first)).To(BeFalse())
		Expect(get("/later/git", &view)).To(Equal(http.StatusOK))
		Expect(view.Combined).To(BeTrue())
	})

	It("says why a directory has no git view", func() {
		plain := GinkgoT().TempDir()
		Expect(start("plain", preparedRun{Cwd: plain}).workspace.GitUnavailable).To(Equal("Not a git repository"))
		Expect(get("/plain/git", &RunGitView{})).To(Equal(http.StatusNotFound))
		runGitCommand(plain, "init", "-q")
		Expect(start("unborn", preparedRun{Cwd: plain}).workspace.GitUnavailable).To(Equal("This repository has no commits yet"))
	})

	It("writes no ref unless the host tracks git", func() {
		stream := newRunStream()
		stream.trackWorkspace(ctx, preparedRun{Cwd: repo})
		Expect(stream.workspace).To(BeNil())
		Expect(runGitCommand(repo, "for-each-ref", "refs/snapshots")).To(BeEmpty())
	})

	It("cuts an oversized patch at a line", func() {
		patch, truncated := capPatch([]byte("one\ntwo\nthree\n"), 9)
		Expect(string(patch)).To(Equal("one\ntwo\n"))
		Expect(truncated).To(BeTrue())
	})
})

var _ = Describe("finishing a chat run", func() {
	It("ends an idle chat as successful and refuses a busy one", func() {
		chat := newChatSession("finish-run", claudeAgentRender(""), 0, newRunStream(), nil)
		Expect(chat.finish()).To(MatchError(ContainSubstring("still working")))

		ended := make(chan error, 1)
		go func() {
			_, err := chat.waitForMessage(context.Background(), PromptRunSummary{})
			ended <- err
		}()
		Eventually(chat.finish).Should(Succeed())
		Eventually(ended).Should(Receive(MatchError(errChatIdle)))
	})

	It("answers a message that arrived before the chat ended", func() {
		chat := newChatSession("finish-queued", claudeAgentRender(""), 0, newRunStream(), nil)
		chat.finishing = true
		chat.queue = []ChatQueuedMessage{{MessageID: "m1", Text: "one more"}}
		message, err := chat.waitForMessage(context.Background(), PromptRunSummary{})
		Expect(err).NotTo(HaveOccurred())
		Expect(message.Text).To(Equal("one more"))
		Expect(chat.finishing).To(BeFalse())
	})
})
