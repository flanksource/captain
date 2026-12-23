package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	promptlib "github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/commons-db/git"
	"github.com/spf13/cobra"
)

const (
	promptUIPath = "/run"
	// promptUISettle keeps the server up after the result is in, so the page can
	// read the run's final transcript and changes.
	promptUISettle = 2 * time.Second
	// A detached server stops once nothing runs and it has had no request for
	// promptUIIdleTimeout, or has been up for promptUIMaxIdleAge.
	promptUIIdleTimeout = 5 * time.Minute
	promptUIMaxIdleAge  = 30 * time.Minute
)

// PromptUISeed is what the run page starts from: where the command was run, and
// the prompt, variables and runtime its flags named.
type PromptUISeed struct {
	Place    PromptUIPlace `json:"place"`
	Branches []string      `json:"branches"`
	// ExitMode is "result" when the command ends with the first run's result and
	// "detached" when the server outlives it.
	ExitMode string `json:"exitMode"`
	// Prompt is the id of a saved prompt; empty starts from a one-off one.
	Prompt    string         `json:"prompt,omitempty"`
	Variables map[string]any `json:"variables,omitempty"`
	Presets   []string       `json:"presets,omitempty"`
	Spec      *api.Spec      `json:"spec,omitempty"`
	Runtimes  []api.Model    `json:"runtimes,omitempty"`
}

type PromptUIPlace struct {
	Directory      string `json:"directory"`
	Branch         string `json:"branch,omitempty"`
	Dirty          int    `json:"dirty"`
	GitUnavailable string `json:"gitUnavailable,omitempty"`
}

// promptUI is a `prompt run --ui` invocation, carried on the command's context.
type promptUI struct {
	root    *cobra.Command
	version string
	stderr  io.Writer
	detach  bool
}

type promptUIContextKey struct{}

func promptUIFromContext(ctx context.Context) *promptUI {
	ui, _ := ctx.Value(promptUIContextKey{}).(*promptUI)
	return ui
}

// promptUIRefusedFlags cannot be honoured by a run started from the page.
var promptUIRefusedFlags = []string{
	"batch", "batch-concurrency", "attach", "no-stream", "api-key", "api-url", "resume-fallback", "interactive",
}

// AttachPromptUI adds --ui and --detach to `prompt run`. They are persistent
// flags of that command so they stay out of its HTTP operation.
func AttachPromptUI(root *cobra.Command, version string) error {
	cmd, _, err := root.Find([]string{"prompt", "run"})
	if err != nil || cmd == nil || cmd.Name() != "run" || cmd.RunE == nil {
		return errors.New("--ui requires a generated prompt run command")
	}
	var ui, detach bool
	cmd.PersistentFlags().BoolVar(&ui, "ui", false, "Choose the prompt, model and variables in the browser, then watch and chat with the run")
	cmd.PersistentFlags().BoolVar(&detach, "detach", false, "With --ui, keep serving in the background and return the terminal")
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if detach && !ui {
			return errors.New("--detach requires --ui")
		}
		if !ui {
			return run(cmd, args)
		}
		launcher := &promptUI{root: root, version: version, stderr: cmd.ErrOrStderr(), detach: detach}
		if isPromptUIChild() {
			return launcher.serveDetached(cmd.Context())
		}
		for _, name := range promptUIRefusedFlags {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s cannot be used with --ui", name)
			}
		}
		if len(args) > 1 {
			return errors.New("input files cannot be used with --ui")
		}
		cmd.SetContext(context.WithValue(cmd.Context(), promptUIContextKey{}, launcher))
		return run(cmd, args)
	}
	return nil
}

// run serves the page for the prompt the command line named and returns the
// first run's result, or, detached, the server's address.
func (ui *promptUI) run(ctx context.Context, id string, opts AIPromptOptions) (PromptRunResult, error) {
	stdin, err := readStdinIfCLI(ctx)
	if err != nil {
		return PromptRunResult{}, err
	}
	seed, dirs, err := promptUISeedFor(ctx, id, opts, stdin)
	if err != nil {
		return PromptRunResult{}, err
	}
	if ui.detach {
		return ui.startDetached(ctx, promptUIHandoff{Seed: seed, PromptDirs: dirs})
	}
	seed.ExitMode = "result"
	return ui.serveResult(ctx, seed, dirs)
}

func (ui *promptUI) serveResult(ctx context.Context, seed PromptUISeed, dirs []string) (PromptRunResult, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		result PromptRunResult
		err    error
	}
	var claim sync.Once
	claimed, done := make(chan struct{}), make(chan outcome, 1)
	server := &promptUIServer{seed: seed, listening: func(url string) {
		fmt.Fprintf(ui.stderr, "Prompt UI: %s\n", url)
	}}
	server.onLaunch = func(handle PromptRunResult) {
		claim.Do(func() {
			close(claimed)
			go func() {
				result, err := awaitPromptUIResult(ctx, handle)
				done <- outcome{result, err}
				time.Sleep(promptUISettle)
				cancel()
			}()
		})
	}
	serveErr := ui.serve(ctx, server, dirs, true)
	select {
	case <-claimed:
	default:
		return PromptRunResult{}, errors.Join(serveErr, errors.New("no prompt was run"))
	}
	select {
	case ended := <-done:
		return ended.result, ended.err
	case <-time.After(promptUISettle):
		return PromptRunResult{Status: "failed"}, errors.Join(serveErr, errors.New("the server stopped before the run ended"))
	}
}

// serve runs the server until ctx ends, tracking every run's tree, and removes
// the snapshots that took.
func (ui *promptUI) serve(ctx context.Context, server *promptUIServer, dirs []string, open bool) error {
	promptRuns.enableGit()
	promptRuns.enableApprovals()
	err := RunServe(ctx, ui.root, ServeOptions{Host: "localhost", Open: open, PromptDirs: dirs, promptUI: server}, ui.version, io.Discard, ui.stderr)
	dropCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return errors.Join(err, promptRuns.dropSnapshots(dropCtx))
}

// awaitPromptUIResult waits for a launched run, or every member of a batch, and
// answers what a synchronous run would have.
func awaitPromptUIResult(ctx context.Context, handle PromptRunResult) (PromptRunResult, error) {
	if len(handle.Runs) == 0 {
		if handle.RunID == "" {
			return handle, nil
		}
		summary, err := AwaitPromptRun(ctx, handle.RunID)
		return promptUIResult(summary, err)
	}
	result, errs := handle, []error{}
	result.Status, result.Succeeded, result.Failed = "completed", 0, 0
	for i := range result.Runs {
		item := &result.Runs[i]
		if item.Status == "skipped" {
			continue
		}
		summary, err := AwaitPromptRun(ctx, item.RunID)
		run, err := promptUIResult(summary, err)
		item.Status, item.Text, item.Error = run.Status, run.Text, summary.Error
		item.InputTokens, item.OutputTokens, item.CostUSD, item.Duration = run.InputTokens, run.OutputTokens, run.CostUSD, run.Duration
		if err != nil {
			result.Status = "failed"
			result.Failed++
			errs = append(errs, err)
			continue
		}
		result.Succeeded++
	}
	return result, errors.Join(errs...)
}

func promptUIResult(summary PromptRunSummary, err error) (PromptRunResult, error) {
	if err == nil && !summary.Success {
		err = fmt.Errorf("prompt run %q did not succeed: %s", summary.RunID, summary.Error)
	}
	result := PromptRunResult{
		RunID: summary.RunID, Status: "completed", SessionID: summary.SessionID,
		Model: summary.Model, Provider: summary.Provider, Mode: summary.Mode,
		Text: summary.Text, StructuredOutput: summary.StructuredOutput,
		InputTokens: summary.InputTokens, OutputTokens: summary.OutputTokens, CostUSD: summary.CostUSD, Duration: summary.Duration,
	}
	if err != nil {
		result.Status = "failed"
	}
	if stream, ok := promptRuns.get(summary.RunID); ok {
		if result.Text == "" {
			entries, _, _, _ := stream.snapshot()
			result.Text = lastAssistantText(entries)
		}
		if frame := stream.workspaceFrame(); frame != nil {
			result.Dir = frame.Directory
		}
	}
	return result, err
}

// lastAssistantText is the agent's final message: a chat's summary carries none.
func lastAssistantText(entries []session.Message) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Role != "assistant" {
			continue
		}
		var text []string
		for _, part := range entries[i].Parts {
			if part.Type == session.PartText && strings.TrimSpace(part.Text) != "" {
				text = append(text, part.Text)
			}
		}
		if len(text) > 0 {
			return strings.Join(text, "\n\n")
		}
	}
	return ""
}

// promptUISeedFor turns the command line into the page's starting point. dirs
// are the prompt folders the server needs beyond its own, to list the prompt.
func promptUISeedFor(ctx context.Context, id string, opts AIPromptOptions, stdin string) (seed PromptUISeed, dirs []string, err error) {
	if path, ok := promptFileRef(opts.PromptRef); ok && strings.TrimSpace(id) == "" && strings.HasSuffix(path, ".prompt") {
		id, opts.Prompt, opts.PromptRef = path, "", ""
	}
	spec, err := opts.requestSpec()
	if err != nil {
		return seed, nil, err
	}
	spec.Prompt.System, spec.Prompt.AppendSystem = opts.System, opts.AppendSystem
	if opts.Timeout != "" {
		spec.Budget.Timeout = opts.Timeout
	}
	seed.Runtimes = fallbackModelsFromFlags(opts.MultiModels)
	if opts.PresetsSet {
		seed.Presets = append([]string{}, opts.Presets...)
	}
	switch {
	case strings.TrimSpace(id) != "" && !isStdinToken(id):
		if seed.Prompt, seed.Variables, dirs, err = promptUISavedPrompt(ctx, id, opts, stdin); err != nil {
			return seed, nil, err
		}
	case strings.TrimSpace(id) != "" || opts.Prompt != "" || strings.TrimSpace(stdin) != "":
		// Ad-hoc text is rendered here, so its variables and piped input are
		// already in the text the page shows.
		rendered, err := renderPromptCLI(ctx, id, opts, opts.Vars, stdin)
		if err != nil {
			return seed, nil, err
		}
		spec.Prompt.User = rendered.Input.Prompt.User
	default:
		vars, err := ParsePromptVariables(opts, opts.Vars, "", false)
		if err != nil {
			return seed, nil, err
		}
		seed.Variables = vars.Data
	}
	if len(spec.Fields()) > 0 {
		seed.Spec = &spec
	}
	return seed, dirs, nil
}

func promptUISavedPrompt(ctx context.Context, id string, opts AIPromptOptions, stdin string) (string, map[string]any, []string, error) {
	saved, err := loadSavedConfig()
	if err != nil {
		return "", nil, nil, err
	}
	body, err := loadPromptContent(ctx, promptContentOptions{ID: id, Prompt: opts, Stdin: stdin, Config: &saved})
	if err != nil {
		return "", nil, nil, err
	}
	vars, err := ParsePromptVariables(opts, opts.Vars, stdin, body.UsedStdin)
	if err != nil {
		return "", nil, nil, err
	}
	if _, piped := vars.Data["input"]; piped && strings.TrimSpace(stdin) != "" && !referencesInput(body.Text) {
		if !vars.StdinBoundToVar {
			return "", nil, nil, fmt.Errorf("prompt %s does not use {{input}}, so --ui would drop the piped input; bind it with -V name=-", id)
		}
		delete(vars.Data, "input")
	}
	if body.Record.Source.Kind != "file" {
		return body.Record.ID, vars.Data, nil, nil
	}
	dir, err := promptlib.ResolveDir(filepath.Dir(body.Record.Path), "")
	if err != nil {
		return "", nil, nil, err
	}
	return encodePromptID("local", hashPromptDir(dir), filepath.Base(body.Record.Path)), vars.Data, []string{dir}, nil
}

// promptUIPlace describes dir as it is now.
func promptUIPlace(ctx context.Context, dir string) (PromptUIPlace, []string) {
	place, branches := PromptUIPlace{Directory: dir}, []string{}
	status := exec.CommandContext(ctx, "git", "status", "--porcelain=v1", "--branch")
	status.Dir, status.Env = dir, append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	out, err := status.CombinedOutput()
	if err != nil {
		place.GitUnavailable = "Not a git repository"
		if !strings.Contains(string(out), "not a git repository") {
			place.GitUnavailable = "Git could not read this directory: " + strings.TrimSpace(string(out))
		}
		return place, branches
	}
	head, changes, _ := strings.Cut(string(out), "\n")
	head = strings.TrimPrefix(head, "## ")
	if strings.HasPrefix(head, "No commits yet") {
		place.GitUnavailable = "This repository has no commits yet"
		return place, branches
	}
	if !strings.HasPrefix(head, "HEAD (no branch)") {
		place.Branch, _, _ = strings.Cut(head, "...")
	}
	place.Dirty = strings.Count(changes, "\n")
	refs, err := git.LocalBranches(ctx, dir)
	if err != nil {
		place.GitUnavailable = "Git could not list this repository's branches: " + err.Error()
		return place, branches
	}
	for _, ref := range refs {
		branches = append(branches, ref.Name)
	}
	return place, branches
}

// promptUIServer is the state of a server started for the run page.
type promptUIServer struct {
	seed PromptUISeed
	// listening is told the page's address once the server accepts requests.
	listening func(url string)
	// onLaunch is told every run the page starts.
	onLaunch func(PromptRunResult)

	mu       sync.Mutex
	inFlight int
	lastSeen time.Time
}

type promptLaunchObserverKey struct{}

func observePromptLaunch(ctx context.Context, handle PromptRunResult) {
	if observe, ok := ctx.Value(promptLaunchObserverKey{}).(func(PromptRunResult)); ok {
		observe(handle)
	}
}

// middleware reports launches to the server and counts its requests. A nil
// server, plain `captain serve`, needs neither.
func (s *promptUIServer) middleware(next http.Handler) http.Handler {
	if s == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.track(1)
		defer s.track(-1)
		if s.onLaunch != nil {
			r = r.WithContext(context.WithValue(r.Context(), promptLaunchObserverKey{}, s.onLaunch))
		}
		next.ServeHTTP(w, r)
	})
}

func (s *promptUIServer) track(delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inFlight += delta
	s.lastSeen = time.Now()
}

// idle reports whether a server up since started has nothing left to serve. A
// live run, an idle chat included, always keeps it up.
func (s *promptUIServer) idle(now, started time.Time, live int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if live > 0 {
		return false
	}
	return now.Sub(started) >= promptUIMaxIdleAge || (s.inFlight == 0 && now.Sub(s.lastSeen) >= promptUIIdleTimeout)
}

// handlePromptUISeed answers the page's starting point. Under plain `captain
// serve` that is an empty prompt in the server's directory.
func handlePromptUISeed(server *promptUIServer, dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		seed := PromptUISeed{ExitMode: "detached"}
		if server != nil {
			seed = server.seed
		}
		seed.Place, seed.Branches = promptUIPlace(r.Context(), dir)
		writeServeJSON(w, http.StatusOK, seed)
	}
}
