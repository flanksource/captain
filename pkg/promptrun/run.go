// Package promptrun runs one resolved prompt spec through captain's
// generate→verify loop: attachment checks, provider construction, tool-policy
// enforcement, the workflow's commit and verify hooks, the caller's own hooks,
// the setup plugin, and finally the agent.Runner.
//
// It is the seam `captain prompt run` and an embedding host (gavel's todo
// lifecycle) share. Both used to assemble the same pieces by hand and drifted:
// one applied the budget timeout and the other did not, one refused an
// unenforceable tool policy before the first model call and the other let the
// provider discover it mid-run. One function means one definition of a run.
//
// What stays with the caller: rendering the prompt and resolving its spec,
// resolving attachments against a store, and streaming events to whoever is
// watching (OnEvent is the tap for that). Recording the run is Captain's: a
// caller that sets Input.Record describes where the run belongs and writes only
// its own rows, through Recording.Link.
package promptrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/agent"
	"github.com/flanksource/captain/pkg/ai/agent/verify"
	"github.com/flanksource/captain/pkg/ai/middleware"
	"github.com/flanksource/captain/pkg/ai/tools/exectool"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptcontext"
	"github.com/flanksource/captain/pkg/runclock"
	"github.com/flanksource/captain/pkg/runtimeprofiles"
	"github.com/flanksource/commons-db/workspace"
	"github.com/flanksource/commons/logger"
)

// Transcript is one of an agent's transcript files, whole: Source is the agent (claude, codex),
// and Name the file's path under that agent's transcript directory.
type Transcript struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	Data   []byte `json:"data"`
}

// EnvironmentEvent is one thing that happened to a whole run's environment: Kind names it (such as
// created, workspace, commits, exited, stopped, deleted), Message says it to a person, and Data
// holds its details. Data never holds a secret.
type EnvironmentEvent struct {
	Kind    string
	Message string
	Data    map[string]any
}

// Input is everything one run needs.
type Input struct {
	// Resolved is the rendered prompt's spec and the layer trace it was resolved
	// through. Resolved.Spec is what runs; the trace, provenance and warnings are
	// what a recorded run files next to it. Attachments must already be resolved
	// (see api.AttachmentRef.IsPrepared): the store that resolves them belongs to
	// the caller.
	Resolved api.ResolvedSpec
	// RuntimePresets and RuntimeProfile are the runtime catalog selections the
	// spec was resolved from, recorded on the run when Record is set. Nil means
	// the run used none.
	RuntimePresets *runtimeprofiles.PresetResolution
	RuntimeProfile *runtimeprofiles.Resolution
	// Record files the run in Captain's store: admitted before dispatch, started
	// once setup has run, and finished with its outcome. Nil runs unrecorded.
	Record *Recording
	// Approvals enables Captain's durable, per-run tool approval broker.
	Approvals *ApprovalOptions
	// Config builds the provider: model, credentials, sandbox, cache, and the
	// OnApproval broker. Ignored for construction when Provider is set.
	Config ai.Config
	// Provider, when set, is used as-is and is taken to own the workspace — a
	// remote-executing sandbox that materialises the checkout on its own side,
	// or a test double. Run then adds no setup hook. Nil means Run constructs
	// the provider from Config and prepares Request.Setup through the setup
	// plugin, in-process — unless Config.SandboxSelection executes remotely, in
	// which case Run takes RemoteProvider as if the caller had passed it, or runs
	// whole runs, in which case Run hands the run to its RemoteRunner.
	Provider ai.Provider
	// Hooks are the caller's own agent hooks — a host's commit pipeline, an
	// environment stamp. They sit after the workflow's checks and before setup,
	// so a Post hook of theirs at PhaseRun still sees a live worktree.
	Hooks []any
	// HostData is what Hooks are built from, for a run a sandbox runs whole in an
	// environment of its own, where live hooks can't go: the host's own program
	// there rebuilds them from it. A host sets both, and the run uses whichever
	// fits where it executes.
	HostData json.RawMessage
	// EnvironmentOutput receives the output of a whole run's environment, its
	// program's own log, for a caller that shows it; nil leaves it to the
	// sandbox, which keeps a log of its own.
	EnvironmentOutput io.Writer
	// BeforeEnvironment is called with the UID of the actor a whole run's environment is created as,
	// once it exists and before it first runs, for a host that registers what the environment's
	// external volumes serve. An error ends the run and deletes the environment. A kept environment
	// that already exists doesn't call it.
	BeforeEnvironment func(ctx context.Context, actorUID string) error
	// TakeOver, when set, is the attachment a whole run's sandbox reported, in its attached
	// environment event's data, for a run already running in its environment: the run is taken
	// over there, its messages handed over from its start, instead of a run being started.
	TakeOver json.RawMessage
	// Seen is how many of a taken-over run's messages the caller that relayed it before handled, as
	// OnRelaying numbered them. They are relayed again as replayed, and their calls are answered one
	// at a time, in the order the run made them.
	Seen int
	// OnRelaying, when set, is told each of a whole run's messages' number, counted from the run's
	// start, before the message is handled, and whether it is replayed (at most Seen).
	OnRelaying func(n int, replayed bool)
	// OnEnvironmentEvent receives what happens to a whole run's environment as it happens: created
	// or opened, the workspace written into it, the commits brought back, the program's exit, and
	// whether the environment was deleted or kept. nil drops them.
	OnEnvironmentEvent func(EnvironmentEvent)
	// OnTranscript receives a whole run's transcript files as its agent writes
	// them in its environment, each whole as it is now: source is the agent
	// (claude, codex), or api for the API-mode calls captain transcribes there
	// (TranscribeAPICalls), and name the file's path under that transcript
	// directory. nil leaves them to the sandbox, which keeps them where the
	// agent would here. A local run's transcripts are already here.
	OnTranscript func(source, name string, data []byte)
	// SeedTranscripts are the transcript files a whole run's environment
	// needs to resume Resolved.Spec.SessionID, named as OnTranscript names
	// them. A caller that sets OnTranscript keeps transcripts itself, so it
	// must pass them to resume; one that doesn't may leave them out, and the
	// sandbox reads the session's files where the agent keeps them here.
	SeedTranscripts []Transcript
	// HostCalls answer, by name, what the host's own program in a whole run's
	// environment asks of the host: things only the caller can do, such as
	// pushing to a PR with credentials the environment never holds. A call of a
	// name with no answer is refused.
	HostCalls map[string]func(ctx context.Context, data json.RawMessage) (json.RawMessage, error)
	// CallerOwnsCommits hands committing to Hooks: Run builds no commit hook of
	// its own from Workflow.Commits, and leaves the declaration on the request so
	// the recorded spec still says what the run commits and validation of that
	// declaration still runs. It is for a host whose commit pipeline is its own
	// (gavel's pre-commit gates and trailers) — without it that host commits the
	// same tree twice, and stripping Workflow.Commits to avoid it drops the
	// declaration from the spec. Setting it with no Hooks is an error: nothing
	// would commit.
	CallerOwnsCommits bool
	// Verify configures the workflow's verifiers. Provider is filled from the
	// run's provider when nil, and RunSpec from the resolved request; Progress
	// receives in-flight snapshots.
	Verify verify.Options
	// TranscribeAPICalls has a run with no Record write the transcript of each
	// API-mode model call no recorder transcribes, under captain's API transcript
	// root (history.APITranscriptRoot), one session each: an agent or CLI run's
	// API-mode fallback, and the verification prompts an API-mode model judges.
	// A CLI that keeps no transcript an environment ships has the token counts
	// its results report written the same way, as its model's calls.
	// A whole API-mode run's own turns are left to the caller, whose recorder
	// transcribes them from OnEvent. A whole run's environment sets it, and
	// ships what it writes as its transcripts.
	TranscribeAPICalls bool
	// OnEvent taps the live event stream: the model's events and the hooks'. It
	// takes the runner's own signature — a renderer needs the turn an event
	// belongs to, and a single-turn caller ignores it.
	OnEvent func(iter int, ev ai.Event)
	// OnWorkspace is told, once setup has run and before the agent starts, the
	// directory the run works in and the workspace setup prepared there, nil when
	// setup has no checkout. It is not called for a run that executes elsewhere.
	OnWorkspace func(ctx context.Context, cwd string, ws *workspace.Workspace)
	// Timeout bounds the whole run when the spec's budget.timeout is empty. There
	// is no default: a run nobody bounded is the host's configuration to fix, and
	// inventing a ceiling here killed long runs with nothing to point at.
	Timeout time.Duration
	// MaxIterations overrides the workflow's verify.maxIterations for a caller
	// that names the loop bound itself (`captain ai agent --max-iterations`);
	// zero means the workflow decides.
	MaxIterations int
	// Scope overrides the workflow's verify.scope; empty means the workflow
	// decides.
	Scope agent.Scope
	// NoStream forces buffered execution even on a streaming provider.
	NoStream bool
	// Repo is the root of the tree the run's changed files are recorded relative
	// to; empty means the request's cwd.
	Repo string
	// ContextSources are where Run discovers prompt.context hooks
	// (promptcontext.DefaultSources, plus a host's own). Run applies them to
	// Resolved.Spec before admission, so what is recorded and every verify retry
	// carry the enriched prompt. Empty leaves the prompt untouched.
	ContextSources []promptcontext.Source
	// Catalogs are the tool catalogs the calling host provides in-process, keyed by
	// the name a spec selects them under (spec.MCP). Run lists each selected one
	// under its own context, so the host must hand over a catalog whose handlers
	// keep the values they need from that context or from the one they were
	// built under. A selected catalog missing here fails the run.
	Catalogs map[string]api.ToolProvider

	// inlineTools is the workspace the spec's inline tools run in, bound by
	// bindInlineTools; Hooks orders its refresh after setup.
	inlineTools *exectool.Workspace
	// recorder is the recorded run's own recorder, set once it is admitted, so a
	// child prompt a hook starts is filed under it.
	recorder *Recorder
	// apiCalls transcribes the API-mode calls of a run that TranscribeAPICalls,
	// set once its provider is built and shared with its child prompts.
	apiCalls *apiCalls
}

type ApprovalOptions struct {
	RequestedBy string
}

// Run executes one prompt run and returns its outcome. A failing verdict is a
// Result with Passed=false, not an error; an error means the run itself could
// not complete — a hook failed, the provider failed, the policy is unenforceable.
//
// With Input.Record set the run is filed as it happens: admitted before
// anything else (a Link failure dispatches nothing), started by a hook that
// trails setup, and finished with its outcome whether it passed, failed or was
// stopped. A run its caller detached from is not finished: it stays running, for the caller that
// takes it over to finish. Result.PromptRunID names the row; a store error fails the run.
func Run(ctx context.Context, in Input) (Result, error) {
	if err := validateApprovalOptions(in, true); err != nil {
		return Result{}, err
	}
	if err := applyContext(ctx, &in); err != nil {
		return Result{}, err
	}
	if err := bindInlineTools(&in); err != nil {
		return Result{}, err
	}
	if err := bindMCPTools(ctx, &in); err != nil {
		return Result{}, err
	}
	if in.Record == nil {
		result, _, err := execute(ctx, in, nil)
		return result, err
	}
	run, err := Admit(ctx, in)
	if err != nil {
		return Result{}, err
	}
	rec := newRecorder(ctx, in.Record, run)
	if len(in.TakeOver) > 0 {
		rec.continueTakenOver(run)
	}
	result, stopped, runErr := execute(ctx, in, rec)
	if errors.Is(runErr, ErrDetached) {
		return rec.Detach(result, runErr)
	}
	return rec.Complete(in.Record.Outcome, result, runErr, stopped)
}

// execute is one run, recorded through rec when it is non-nil. stopped reports
// that the run ended because its context did — cancelled or out of time.
func execute(ctx context.Context, in Input, rec *Recorder) (Result, bool, error) {
	start := time.Now()
	admission, err := preflight(in)
	if err != nil {
		return Result{}, false, err
	}
	for _, warning := range admission.warnings {
		logger.Warnf("promptrun: %s", warning)
	}
	in.Config.Model = admission.model
	ctx, cancel := runclock.WithTimeout(ctx, admission.timeout)
	defer cancel()
	if err := bindApprovals(ctx, &in, rec); err != nil {
		return Result{}, false, err
	}
	announceApprovals(&in)
	if err := bindToolApprovals(&in); err != nil {
		return Result{}, false, err
	}
	if in.Record != nil && in.Record.Admitted != nil {
		if err := in.Record.Admitted(); err != nil {
			return Result{}, false, fmt.Errorf("promptrun: the host refused the admitted run: %w", err)
		}
	}
	if runner, closeRunner, err := remoteRunner(in); err != nil {
		return Result{}, false, err
	} else if runner != nil {
		defer closeRunner()
		result, err := runRemotely(ctx, in, runner, admission.model, rec)
		return ended(ctx, result, err)
	}
	releaseRemote, err := relocate(&in)
	if err != nil {
		return Result{}, false, err
	}
	defer releaseRemote()
	provider, release, err := buildProvider(in)
	if err != nil {
		return Result{}, false, err
	}
	defer release()
	if in.TranscribeAPICalls && rec == nil && in.apiCalls == nil {
		in.apiCalls = newAPICalls(in, executingRuntime(provider, admission.model))
	}

	hooks, err := runHooks(ctx, &in, provider, admission.model, rec)
	if err != nil {
		return Result{}, false, err
	}
	streamer, err := runnerProvider(provider, in.NoStream, in.Resolved.Spec.IsVerifyOnly())
	if err != nil {
		return Result{}, false, err
	}

	var identity runIdentity
	conversation := in.apiCalls.conversation(provider)
	runner := &agent.Runner[string]{
		Provider: streamer, Request: in.Resolved.Spec, Hooks: hooks,
		MaxIterations: maxIterations(in), Repo: repoOf(in), Cwd: in.Resolved.Spec.Cwd(), Scope: scopeOf(in),
		OnEvent: func(iter int, ev ai.Event) {
			identity.observe(ev)
			conversation.observe(ev)
			if rec != nil {
				rec.Observe(iter, ev)
			}
			if in.OnEvent != nil {
				in.OnEvent(iter, ev)
			}
		},
	}
	out, runErr := runner.Run(ctx)
	conversation.close(runErr)
	result, resultErr := newResult(out, identity, time.Since(start))
	if ctx.Err() == nil && runErr == nil {
		runErr = resultErr
	}
	return ended(ctx, result, runErr)
}

// ended is how a run that returned result and err ended, and whether it was
// stopped: it was when its context ended.
func ended(ctx context.Context, result Result, err error) (Result, bool, error) {
	if ctx.Err() == nil {
		return result, false, err
	}
	// A stream the stop closed can end the turn before the loop sees the
	// context: the run still did not complete, and must not read as done.
	if err == nil {
		err = fmt.Errorf("promptrun: run stopped: %w", context.Cause(ctx))
	}
	return result, true, err
}

// runHooks is Hooks plus, for a recorded run, the recorder: its progress tap
// wraps the caller's, and its hook trails setup so it records the spec setup
// produced.
func runHooks(ctx context.Context, in *Input, provider ai.Provider, model api.Model, rec *Recorder) ([]any, error) {
	if rec == nil {
		return Hooks(ctx, *in, provider)
	}
	if err := recordOn(in, rec, executingRuntime(provider, model), model); err != nil {
		return nil, err
	}
	hooks, err := Hooks(ctx, *in, provider)
	if err != nil {
		return nil, err
	}
	return append(hooks, rec.hook()), nil
}

// recordOn readies rec to file the run in describes, served by runtime: the
// caller tools it offers, its transcript, and its verification progress, which
// rec files ahead of the caller's tap.
func recordOn(in *Input, rec *Recorder, runtime api.Runtime, model api.Model) error {
	rec.prepare(runtime, model, in.Resolved.Spec, in.Config.SessionID)
	if err := rec.offerTools(in.Config.Tools, in.Resolved.Spec); err != nil {
		return err
	}
	rec.transcribeAPIRun()
	callerProgress := in.Verify.Progress
	in.Verify.Progress = func(report api.VerifyReport) {
		rec.Progress(report)
		if callerProgress != nil {
			callerProgress(report)
		}
	}
	in.recorder = rec
	return nil
}

// executingRuntime is the runtime that actually serves the run: the provider's
// own, or — for a verify-only run that built none — the resolved model's.
func executingRuntime(provider ai.Provider, model api.Model) api.Runtime {
	if provider != nil {
		return provider.GetRuntime()
	}
	return api.RuntimeOf(model.Provider, model.Mode)
}

func maxIterations(in Input) int {
	if in.MaxIterations > 0 {
		return in.MaxIterations
	}
	return verify.MaxIterationsForWorkflow(in.Resolved.Spec.Workflow)
}

func scopeOf(in Input) agent.Scope {
	if in.Scope != "" {
		return in.Scope
	}
	return verify.ScopeForWorkflow(in.Resolved.Spec.Workflow)
}

// validateAttachments refuses a request whose attachments were never resolved
// — a path or URL the provider would have to fetch itself — and one whose
// resolved attachments the selected models cannot accept.
func validateAttachments(refs []api.AttachmentRef, model api.Model) error {
	if len(refs) == 0 {
		return nil
	}
	for i, ref := range refs {
		if !ref.IsPrepared() {
			return fmt.Errorf("promptrun: attachment %d (%s) is not resolved; resolve attachments against a store before running", i, ref.Path+ref.URL+ref.ID)
		}
	}
	models := append([]api.Model{model}, model.Fallbacks...)
	return ai.ValidateAttachmentCompatibility(models, refs)
}

// executingModel follows provider construction, including caller-owned providers.
func executingModel(in Input) api.Model {
	if in.Provider != nil {
		return suppliedModel(in.Provider)
	}
	if in.Resolved.Spec.IsVerifyOnly() && in.Verify.Provider != nil {
		return suppliedModel(in.Verify.Provider)
	}
	if in.Config.Model.Name != "" || in.Config.Model.Provider != nil {
		return in.Config.Model
	}
	return in.Resolved.Spec.Model
}

func suppliedModel(provider ai.Provider) api.Model {
	runtime := provider.GetRuntime()
	descriptor, _ := runtime.ModelProvider()
	return api.Model{Name: provider.GetModel(), Provider: descriptor, Mode: runtime.Mode}
}

// runTimeout is the spec's budget.timeout when declared, else the caller's. The
// spec wins because it is what the run's author declared; the caller's value is
// a host default.
//
// There is no third fallback. A compiled-in ceiling capped a run that had
// declared nothing, so a job that legitimately needed an hour died at two
// minutes with a deadline nobody had chosen and nothing naming it.
func runTimeout(in Input) (time.Duration, error) {
	timeout, err := in.Resolved.Spec.Budget.ParseTimeout()
	if err != nil {
		return 0, fmt.Errorf("promptrun: %w", err)
	}
	if timeout > 0 {
		return timeout, nil
	}
	if in.Timeout > 0 {
		return in.Timeout, nil
	}
	return 0, fmt.Errorf("promptrun: no timeout: declare budget.timeout on the spec or set Input.Timeout")
}

// buildProvider returns the caller's provider, or constructs one from Config
// when the run will call a model: a generating run always does, and a
// verify-only run does when it declares judge prompts. A verify-only run of
// commands and fixtures needs none, so none is built — it must work without
// credentials to hand.
func buildProvider(in Input) (ai.Provider, func(), error) {
	release := func() {}
	if in.Provider != nil {
		return in.Provider, release, nil
	}
	if !constructsProvider(in) {
		return nil, release, nil
	}
	cfg := in.Config
	cfg.Model = executingModel(in)
	if in.Resolved.Spec.NoCache {
		cfg.NoCache = true
	}
	provider, err := middleware.NewProvider(cfg)
	if err != nil {
		return nil, release, err
	}
	return provider, func() { closeProvider(provider) }, nil
}

func declaresPrompts(wf *api.Workflow) bool {
	return wf != nil && wf.Verify != nil && len(wf.Verify.Prompts) > 0
}

func closeProvider(provider ai.Provider) {
	if closer, ok := api.ProviderAs[api.CloseableProvider](provider); ok {
		_ = closer.Close()
	}
}

func repoOf(in Input) string {
	if in.Repo != "" {
		return in.Repo
	}
	return in.Resolved.Spec.Cwd()
}
