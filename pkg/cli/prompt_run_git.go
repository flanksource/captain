package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/promptrun"
	dbcontext "github.com/flanksource/commons-db/context"
	"github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons-db/shell"
	"github.com/flanksource/commons-db/workspace"
)

const (
	runGitCommitLimit = 200
	runGitPatchLimit  = 1 << 20
)

// RunWorkspaceFrame is where a run works, as its setup left it. GitUnavailable
// says why there is no git view; Sandbox names the sandbox holding the tree of a
// run that executes elsewhere.
type RunWorkspaceFrame struct {
	Directory      string            `json:"directory,omitempty"`
	Branch         string            `json:"branch,omitempty"`
	Base           string            `json:"base,omitempty"`
	BaseBranch     string            `json:"baseBranch,omitempty"`
	Worktree       *RunWorktreeFrame `json:"worktree,omitempty"`
	GitUnavailable string            `json:"gitUnavailable,omitempty"`
	Sandbox        string            `json:"sandbox,omitempty"`
}

type RunWorktreeFrame struct {
	Path string `json:"path"`
	Kept bool   `json:"kept"`
}

// RunGitView is what changed in a run's tree since the run started. Earlier is
// what the checkout already had uncommitted then. Combined marks a tree another
// run worked in at the same time, whose changes cannot be told apart.
type RunGitView struct {
	Changed  []RunGitFile   `json:"changed"`
	Commits  []RunGitCommit `json:"commits"`
	Earlier  []RunGitFile   `json:"earlier"`
	Combined bool           `json:"combined,omitempty"`
}

type RunGitFile struct {
	Path         string `json:"path"`
	PreviousPath string `json:"previousPath,omitempty"`
	Status       string `json:"status"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	Binary       bool   `json:"binary,omitempty"`
}

type RunGitCommit struct {
	SHA         string    `json:"sha"`
	ShortSHA    string    `json:"shortSha"`
	Title       string    `json:"title"`
	AuthorName  string    `json:"authorName,omitempty"`
	CommittedAt time.Time `json:"committedAt"`
	parent      string
}

type RunGitDiff struct {
	Diff      string `json:"diff"`
	Truncated bool   `json:"truncated,omitempty"`
}

// runGit is one run's tree and the snapshot taken of it when the run started.
type runGit struct {
	runID     string
	startedAt time.Time
	ws        *workspace.Workspace
	start     *workspace.Snapshot

	mu          sync.Mutex
	fingerprint git.Fingerprint
	view        *RunGitView
}

// preparedRun is a run's workspace once its setup has been applied. Workspace is
// nil when the setup has no checkout; Checkout is the one the run declared.
type preparedRun struct {
	Cwd       string
	Workspace *workspace.Workspace
	Checkout  *shell.Checkout
}

func checkoutOf(req ai.Request) *shell.Checkout {
	if req.Setup == nil {
		return nil
	}
	return req.Setup.Checkout
}

// trackSandbox records that the run's tree is on another machine.
func (s *runStream) trackSandbox(cfg ai.Config) {
	if !s.trackGit || !promptrun.Relocates(cfg) {
		return
	}
	s.setWorkspace(RunWorkspaceFrame{Sandbox: firstNonEmpty(cfg.SandboxSelection.Name, string(cfg.SandboxSelection.Kind))}, nil)
}

// trackWorkspace snapshots the tree the run is about to work in, so what the run
// changes can be told from what was there. It writes a ref, so it does nothing
// unless the broker tracks git. A tree git cannot describe is reported on the
// frame: it costs the run its git view, not its execution.
func (s *runStream) trackWorkspace(ctx context.Context, run preparedRun) {
	if !s.trackGit {
		return
	}
	frame, tracked, err := startRunGit(ctx, s.runID(), run)
	if err != nil {
		log.Warnf("prompt run %s: no git view of %s: %v", s.runID(), run.Cwd, err)
		frame.GitUnavailable = "Git could not read this directory: " + err.Error()
	}
	s.setWorkspace(frame, tracked)
}

func (s *runStream) runID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.run.RunID
}

func (s *runStream) setWorkspace(frame RunWorkspaceFrame, tracked *runGit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspace, s.git = &frame, tracked
	s.publishEventLocked(runStreamEvent{name: "workspace", data: frame})
}

func startRunGit(ctx context.Context, runID string, run preparedRun) (RunWorkspaceFrame, *runGit, error) {
	frame := RunWorkspaceFrame{Directory: run.Cwd}
	dbCtx := dbcontext.NewContext(ctx)
	ws := run.Workspace
	if ws == nil {
		var err error
		if ws, err = workspace.Prepare(dbCtx, workspace.Options{Source: run.Cwd, Kind: workspace.KindHead}); err != nil {
			if strings.Contains(err.Error(), "not a git repository") {
				frame.GitUnavailable = "Not a git repository"
				return frame, nil, nil
			}
			return frame, nil, err
		}
	}
	frame.Branch = ws.Branch
	if run.Checkout != nil && run.Checkout.Worktree != nil {
		if wt := run.Checkout.Worktree; wt.Mode != "" && wt.Mode != shell.WorktreeNone {
			frame.BaseBranch = wt.Base
			frame.Worktree = &RunWorktreeFrame{Path: ws.Dir, Kept: wt.Keep || wt.Mode == shell.WorktreeExisting}
		}
	}
	if ws.Base == "" {
		frame.GitUnavailable = "This repository has no commits yet"
		return frame, nil, nil
	}
	start, err := ws.Snapshot(dbCtx, "captain/run/"+runID)
	if err != nil {
		return frame, nil, err
	}
	frame.Base = start.Base
	return frame, &runGit{runID: runID, startedAt: time.Now(), ws: ws, start: start}, nil
}

// read is the run's changes as its tree stands, recomputed only when the tree
// moved: every diff of a working tree writes git objects. A worktree removed
// when the run ended answers with the last view read.
func (g *runGit) read(ctx context.Context) (RunGitView, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := os.Stat(g.ws.Dir); errors.Is(err, os.ErrNotExist) {
		if g.view != nil {
			return *g.view, nil
		}
		return RunGitView{}, errRunTreeRemoved
	}
	fingerprint, err := git.WorktreeFingerprint(ctx, g.ws.Dir)
	if err != nil {
		return RunGitView{}, err
	}
	if g.view != nil && g.fingerprint == fingerprint {
		return *g.view, nil
	}
	dbCtx := dbcontext.NewContext(ctx)
	view := RunGitView{Earlier: []RunGitFile{}}
	if g.view != nil {
		view.Earlier = g.view.Earlier
	} else if g.ws.Kind == workspace.KindHead {
		if view.Earlier, err = g.files(dbCtx, workspace.DiffOptions{From: g.start.Base, To: g.start.Commit}); err != nil {
			return RunGitView{}, err
		}
	}
	if view.Changed, err = g.files(dbCtx, workspace.DiffOptions{From: g.start.Commit}); err != nil {
		return RunGitView{}, err
	}
	history, err := git.LocalLog(ctx, git.LocalLogOptions{Directory: g.ws.Dir, Limit: runGitCommitLimit})
	if err != nil {
		return RunGitView{}, err
	}
	view.Commits = commitsSince(history, g.start.Base)
	g.fingerprint, g.view = fingerprint, &view
	return view, nil
}

var errRunTreeRemoved = newChatError(http.StatusGone, "the run's worktree was removed when the run ended")

func (g *runGit) files(ctx dbcontext.Context, options workspace.DiffOptions) ([]RunGitFile, error) {
	options.Stat = true
	diff, err := g.ws.Diff(ctx, options)
	if err != nil {
		return nil, err
	}
	files := make([]RunGitFile, 0, len(diff.Changes))
	for _, change := range diff.Changes {
		files = append(files, RunGitFile{
			Path: change.Path, PreviousPath: change.From, Status: string(change.Status),
			Additions: change.Additions, Deletions: change.Deletions, Binary: change.Binary,
		})
	}
	return files, nil
}

// commitsSince is history without base and its ancestors. A history that does
// not reach base (rewritten, or longer than was read) names no commits, rather
// than claiming someone else's for the run.
func commitsSince(history []git.Commit, base string) []RunGitCommit {
	bySHA := make(map[string]git.Commit, len(history))
	for _, commit := range history {
		bySHA[commit.SHA] = commit
	}
	commits := []RunGitCommit{}
	if _, ok := bySHA[base]; !ok {
		return commits
	}
	before := map[string]bool{}
	for pending := []string{base}; len(pending) > 0; {
		sha := pending[0]
		pending = pending[1:]
		if commit, ok := bySHA[sha]; ok && !before[sha] {
			before[sha] = true
			pending = append(pending, commit.Parents...)
		}
	}
	for _, commit := range history {
		if before[commit.SHA] || len(commit.Parents) == 0 {
			continue
		}
		commits = append(commits, RunGitCommit{
			SHA: commit.SHA, ShortSHA: commit.ShortSHA, Title: commit.Subject,
			AuthorName: commit.Author.Name, CommittedAt: commit.Date, parent: commit.Parents[0],
		})
	}
	return commits
}

// diff is the patch of one file or commit the current view lists; anything else
// is refused, so a request can never read outside the run's own changes.
func (g *runGit) diff(ctx context.Context, path, commit string) (RunGitDiff, error) {
	if (path == "") == (commit == "") {
		return RunGitDiff{}, newChatError(http.StatusBadRequest, "name one path or one commit to diff")
	}
	view, err := g.read(ctx)
	if err != nil {
		return RunGitDiff{}, err
	}
	if _, err := os.Stat(g.ws.Dir); errors.Is(err, os.ErrNotExist) {
		return RunGitDiff{}, errRunTreeRemoved
	}
	options := workspace.DiffOptions{From: g.start.Commit, Patch: true}
	if path != "" {
		i := slices.IndexFunc(view.Changed, func(file RunGitFile) bool { return file.Path == path })
		if i < 0 {
			return RunGitDiff{}, newChatError(http.StatusNotFound, fmt.Sprintf("the run did not change %q", path))
		}
		options.Paths = []string{path}
		if previous := view.Changed[i].PreviousPath; previous != "" {
			options.Paths = append(options.Paths, previous)
		}
	} else {
		i := slices.IndexFunc(view.Commits, func(c RunGitCommit) bool { return c.SHA == commit })
		if i < 0 {
			return RunGitDiff{}, newChatError(http.StatusNotFound, fmt.Sprintf("the run did not make commit %q", commit))
		}
		options.From, options.To = view.Commits[i].parent, commit
	}
	result, err := g.ws.Diff(dbcontext.NewContext(ctx), options)
	if err != nil {
		return RunGitDiff{}, err
	}
	patch, truncated := capPatch([]byte(result.Patch), runGitPatchLimit)
	return RunGitDiff{Diff: string(patch), Truncated: truncated}, nil
}

// capPatch cuts patch to at most limit bytes, at the end of a line.
func capPatch(patch []byte, limit int) ([]byte, bool) {
	if len(patch) <= limit {
		return patch, false
	}
	return patch[:bytes.LastIndexByte(patch[:limit], '\n')+1], true
}

// drop deletes the start snapshot's ref. It goes through the source checkout,
// which shares the refs and outlives a removed worktree.
func (g *runGit) drop(ctx context.Context) error {
	source := *g.ws
	source.Dir = g.ws.Source
	return source.DropSnapshot(dbcontext.NewContext(ctx), g.start.Name)
}

func (s *runStream) workspaceFrame() *RunWorkspaceFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspace
}

// enableGit has every run launched from now on snapshot its tree; dropSnapshots
// deletes those snapshots.
func (b *runBroker) enableGit() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trackGit = true
}

func (b *runBroker) dropSnapshots(ctx context.Context) error {
	var errs error
	for _, stream := range b.all() {
		if tracked, _ := stream.gitTree(); tracked != nil {
			errs = errors.Join(errs, tracked.drop(ctx))
		}
	}
	return errs
}

func (b *runBroker) all() []*runStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	streams := make([]*runStream, 0, len(b.runs))
	for _, stream := range b.runs {
		streams = append(streams, stream)
	}
	return streams
}

// gitTree is the run's tracked tree, nil without one, and when the run ended,
// zero while it is live.
func (s *runStream) gitTree() (*runGit, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.git, s.endedAt
}

// sharesTree reports whether another run worked in stream's tree while it ran.
func (b *runBroker) sharesTree(stream *runStream) bool {
	mine, ended := stream.gitTree()
	return slices.ContainsFunc(b.all(), func(other *runStream) bool {
		theirs, theirEnd := other.gitTree()
		return other != stream && theirs != nil && theirs.ws.Dir == mine.ws.Dir &&
			(theirEnd.IsZero() || theirEnd.After(mine.startedAt)) &&
			(ended.IsZero() || ended.After(theirs.startedAt))
	})
}

func handlePromptRunGit(b *runBroker) http.HandlerFunc {
	return withRunGit(b, func(r *http.Request, stream *runStream, tracked *runGit) (any, error) {
		view, err := tracked.read(r.Context())
		if err != nil {
			return nil, err
		}
		view.Combined = b.sharesTree(stream)
		return view, nil
	})
}

func handlePromptRunGitDiff(b *runBroker) http.HandlerFunc {
	return withRunGit(b, func(r *http.Request, _ *runStream, tracked *runGit) (any, error) {
		return tracked.diff(r.Context(), r.URL.Query().Get("path"), r.URL.Query().Get("commit"))
	})
}

func withRunGit(b *runBroker, read func(*http.Request, *runStream, *runGit) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream, ok := b.get(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		tracked, _ := stream.gitTree()
		if tracked == nil {
			http.Error(w, "this run has no git view", http.StatusNotFound)
			return
		}
		response, err := read(r, stream, tracked)
		if err != nil {
			writeChatError(w, err)
			return
		}
		writeChatJSON(w, http.StatusOK, response)
	}
}
