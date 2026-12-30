// Package substraterun is the substrate sandbox: it runs a whole prompt run in an agent-substrate
// environment of its own and brings the run's commits back as a branch. A host that offers it
// imports this package, which registers the kind.
package substraterun

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/gitagent"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/captain/pkg/substrate"
	commonsgit "github.com/flanksource/commons-db/git"
	"github.com/flanksource/commons/logger"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The run's directory in its environment, and what the two sides of the run leave in it. The
// environment's program runs in RunDir, so the other paths are relative to it. RunDir is on the
// environment's disk: /tmp may be a tmpfs, which a checkout would fill the environment's memory
// with.
const (
	RunDir = "/var/tmp/captain-run"
	// TaskFile holds the Task.
	TaskFile = "task.json"
	// WorkspaceBundle carries the caller's checkout, uncommitted work included, as Task.Ref.
	WorkspaceBundle = "in.bundle"
	// CommitsBundle is what the run committed, as HEAD on top of Task.Ref. The program writes it
	// before it sends the run's result, and leaves it out when the run committed nothing.
	CommitsBundle = "out/commits.bundle"
	// OutboxDir holds the run's messages, in the segments its output notes (remoterun.Outbox):
	// the process's output is too small to carry them.
	OutboxDir = "outbox"
)

// outboxSegmentLimit is the most bytes the caller reads of one segment of a run's outbox.
const outboxSegmentLimit = 64 << 20

// Task is what the environment's program is handed: the run, and the ref the workspace bundle
// carries the caller's checkout as, or that the prepared checkout's commit gets.
type Task struct {
	Job remoterun.Job `json:"job"`
	Ref string        `json:"ref"`
	// Prepared, when set, is the checkout the environment already holds, in place of a workspace
	// bundle.
	Prepared *PreparedCheckout `json:"prepared,omitempty"`
	// Seeds are the transcripts of the session the run resumes, which the program puts where the
	// agent keeps them before the run.
	Seeds []remoterun.Transcript `json:"seeds,omitempty"`
}

// PreparedCheckout is a checkout of Commit at Dir in the environment, on a volume its template
// mounts, and the command that prepares it before the run.
type PreparedCheckout struct {
	Dir     string   `json:"dir"`
	Commit  string   `json:"commit"`
	Prepare []string `json:"prepare,omitempty"`
}

// Substrate constructs the substrate sandbox from a backend's options. It reaches no cluster:
// each run dials its own connection.
func Substrate(cfg api.SandboxConfig) (api.Sandbox, error) {
	options, err := decodeOptions(cfg)
	if err != nil {
		return nil, err
	}
	return &substrateSandbox{name: cfg.Name, options: options}, nil
}

func init() {
	api.RegisterSandbox(api.SandboxSubstrate, Substrate)
}

type substrateSandbox struct {
	// name is the backend's, for errors.
	name    string
	options options
}

func (s *substrateSandbox) Kind() api.SandboxKind { return api.SandboxSubstrate }

func (s *substrateSandbox) Prepare(context.Context, *api.Spec) (*api.SandboxSession, error) {
	return &api.SandboxSession{}, nil
}

func (s *substrateSandbox) Close() error { return nil }

// IsolatesWorkspace: the run happens in the environment's own checkout.
func (s *substrateSandbox) IsolatesWorkspace() bool { return true }

// ProvidesEgressProxy: the environment holds placeholders; substrate's egress gateway puts the
// real keys into its requests.
func (s *substrateSandbox) ProvidesEgressProxy() bool { return true }

// RunRemote runs in in an environment created for it, or the one the backend keeps, from the
// caller's checkout as it is, and fetches what the run committed into the checkout's repository as
// captain/substrate/<run>. An environment created for the run is deleted however the run ends; a
// kept one is left running, with nothing of the run's still running in it. A caller that detaches
// (promptrun.ErrDetached) leaves the run running, and one with in.TakeOver takes such a run over.
func (s *substrateSandbox) RunRemote(ctx context.Context, in promptrun.Input, started func(api.Spec) error) (result promptrun.Result, runErr error) {
	if len(in.TakeOver) > 0 {
		return s.takeOver(ctx, in, started)
	}
	spec := in.Resolved.Spec
	if len(in.Hooks) > 0 && len(in.HostData) == 0 {
		return promptrun.Result{}, errors.New("sandbox substrate runs the whole run in its environment, where the caller's hooks can't run; set Input.HostData for the environment's program to rebuild them from")
	}
	egress, err := s.options.egressFor(spec.Sandbox)
	if err != nil {
		return promptrun.Result{}, fmt.Errorf("sandbox backend %q: %w", s.name, err)
	}
	// Read before the run's transcripts default to being kept here: whether the caller keeps its own
	// decides whether this machine's home may be read for the session's.
	seeds, err := resumeSeeds(in)
	if err != nil {
		return promptrun.Result{}, err
	}
	run, err := runID()
	if err != nil {
		return promptrun.Result{}, err
	}
	lifetime := s.options.maxLifetime
	if deadline, ok := ctx.Deadline(); ok {
		if lasts := time.Until(deadline).Round(time.Second); lasts > s.options.maxLifetime {
			return promptrun.Result{}, fmt.Errorf("substrate run %s may last %s, longer than the backend's maxLifetime of %s, after which its environment may be swept as left behind; shorten its timeout or raise maxLifetime", run, lasts, s.options.maxLifetime)
		}
		lifetime = time.Until(deadline)
	}
	repo, start, err := s.startingPoint(ctx, firstNonEmpty(in.Repo, spec.Cwd(), "."), run)
	if err != nil {
		return promptrun.Result{}, err
	}
	var workspace string
	var prepared *PreparedCheckout
	if s.options.prepared == "" {
		if workspace, err = bundleWorkspace(ctx, repo, run, start, setupNames(spec)); err != nil {
			return promptrun.Result{}, err
		}
		defer func() { _ = os.Remove(workspace) }()
	} else if names := setupNames(spec); len(names) > 0 {
		return promptrun.Result{}, fmt.Errorf("substrate run %s works in the workspace prepared at %s, which holds none of what its setup names (%s)", run, s.options.prepared, strings.Join(names, ", "))
	} else {
		prepared = &PreparedCheckout{Dir: s.options.prepared, Commit: start.setup, Prepare: s.options.prepare}
	}
	job := remoterun.JobFor(in, in.HostData)
	job.Root = repo
	job.Resolved.Spec.Sandbox = &api.SandboxRef{Mode: api.SandboxOff}
	task, err := json.Marshal(Task{Job: job, Ref: workspaceRef(run), Prepared: prepared, Seeds: seeds})
	if err != nil {
		return promptrun.Result{}, fmt.Errorf("encode the task of substrate run %s: %w", run, err)
	}
	output := &outputLog{to: in.EnvironmentOutput}
	if output.to == nil {
		if output.path, err = logPath(run); err != nil {
			return promptrun.Result{}, err
		}
	}
	report := reporter(in)
	client, err := substrate.Dial(s.options.client)
	if err != nil {
		return promptrun.Result{}, err
	}
	defer func() { _ = client.Close() }()
	env, err := s.environment(ctx, client, substrate.Environment{ID: firstNonEmpty(s.options.environment, environmentPrefix+run), Egress: egress, BeforeResume: in.BeforeEnvironment}, run)
	if err != nil {
		return promptrun.Result{}, err
	}
	placed := map[string]any{"environment": env.ID(), "atespace": env.Atespace(), "spiffeID": env.Actor()}
	where := placement(ctx, client, env, placed)
	if s.options.keep {
		report("opened", "opened kept environment "+env.ID()+where, placed)
	} else {
		placed["template"] = s.options.client.Template
		report("created", "created environment "+env.ID()+where, placed)
	}
	r := &running{run: run, env: env, output: output, report: report}
	defer s.release(ctx, r)
	if err := writeFile(ctx, env, TaskFile, bytes.NewReader(task)); err != nil {
		return promptrun.Result{}, err
	}
	written := map[string]any{"repository": repo, "base": start.base, "commit": start.setup, "runDirectory": "created"}
	if s.options.keep {
		written["runDirectory"] = "reused"
	}
	if err := s.writeWorkspace(ctx, env, workspace, written, report); err != nil {
		return promptrun.Result{}, err
	}
	process := substrate.Process{Command: s.options.command, Cwd: RunDir, Env: s.options.env, Stdin: true, Timeout: lifetime}
	managedCodex := s.managesCodex(spec)
	if managedCodex {
		auth, err := s.options.codex.auth()
		if err != nil {
			return promptrun.Result{}, err
		}
		finish, err := installCodexAuth(ctx, env, auth)
		if err != nil {
			return promptrun.Result{}, err
		}
		defer func() {
			if err := finish(); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("persist Codex login: %w", err))
			}
		}()
		process.Env = map[string]string{"CODEX_HOME": codexHome}
		maps.Copy(process.Env, s.options.env)
	}
	proc, err := env.Start(ctx, process)
	if err != nil {
		return promptrun.Result{}, err
	}
	r.proc = proc
	r.attachment = Attachment{Run: run, Environment: env.ID(), Process: proc.ID(), Repository: repo, Base: start.base, Setup: start.setup,
		Branch: firstNonEmpty(s.options.branch, branch(run))}
	report("attached", "the run's program runs as process "+proc.ID()+" in environment "+env.ID(), r.attachment.data())
	return s.follow(ctx, in, started, r, managedCodex)
}

// takeOver takes over the run in.TakeOver attaches to, which runs in its environment with no
// caller relaying it, as when the caller that started it is gone: the run's messages are handed to
// in's handlers from its start, and the run ends as one RunRemote started does.
func (s *substrateSandbox) takeOver(ctx context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
	var attachment Attachment
	if err := json.Unmarshal(in.TakeOver, &attachment); err != nil {
		return promptrun.Result{}, fmt.Errorf("decode the attachment of the substrate run to take over: %w", err)
	}
	run := attachment.Run
	if attachment.Environment == "" || attachment.Process == "" {
		return promptrun.Result{}, fmt.Errorf("take over substrate run %s: its attachment names no environment or process", run)
	}
	if s.managesCodex(in.Resolved.Spec) {
		return promptrun.Result{}, fmt.Errorf("take over substrate run %s: its Codex login is leased to the caller that started it", run)
	}
	output := &outputLog{to: in.EnvironmentOutput}
	if output.to == nil {
		var err error
		if output.path, err = logPath(run); err != nil {
			return promptrun.Result{}, err
		}
	}
	report := reporter(in)
	client, err := substrate.Dial(s.options.client)
	if err != nil {
		return promptrun.Result{}, err
	}
	defer func() { _ = client.Close() }()
	env, err := client.Open(ctx, substrate.Environment{ID: attachment.Environment, Egress: s.options.egress})
	if status.Code(err) == codes.NotFound {
		return promptrun.Result{}, fmt.Errorf("take over substrate run %s: its environment %s is gone: %w", run, attachment.Environment, err)
	}
	if err != nil {
		return promptrun.Result{}, fmt.Errorf("take over substrate run %s: %w", run, err)
	}
	r := &running{run: run, env: env, proc: env.Process(attachment.Process), attachment: attachment, output: output, report: report}
	defer s.release(ctx, r)
	report("taken-over", "took over the run, whose program runs as process "+attachment.Process+" in environment "+env.ID(), attachment.data())
	return s.follow(ctx, in, started, r, false)
}

// running is a run whose program runs in its environment: one RunRemote started, or one taken over.
type running struct {
	run        string
	env        *substrate.Env
	proc       *substrate.Proc
	attachment Attachment
	output     *outputLog
	report     func(kind, message string, data map[string]any)
	// detached is set once the caller detaches from the run, which is left running: its process,
	// its environment and what it holds there stay.
	detached bool
}

// follow relays r's run to in's handlers until it ends, and brings back what it committed. A
// managed Codex login is read back only once the run's program is gone.
func (s *substrateSandbox) follow(ctx context.Context, in promptrun.Input, started func(api.Spec) error, r *running, managedCodex bool) (promptrun.Result, error) {
	run, env, proc, report := r.run, r.env, r.proc, r.report
	if s.options.keep || managedCodex {
		// The environment outlives the run, so nothing the run started may: the next run would
		// share it with what this one left running. A managed Codex login is read back only once
		// its writer is gone, and this runs before that read.
		defer func() {
			if r.detached {
				return
			}
			if err := proc.Kill(context.WithoutCancel(ctx)); err != nil {
				logger.Warnf("substrate run %s ended, but killing its program in kept environment %s failed: %v", run, env.ID(), err)
			}
		}()
	}
	if err := r.output.copy(ctx, proc); err != nil {
		return promptrun.Result{}, err
	}

	keep := in.OnTranscript
	if keep == nil {
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			keep = keepTranscripts(home, run)
		} else {
			logger.Warnf("substrate run %s's transcripts can't be kept here: %v", run, homeErr)
		}
	}
	var listTranscripts func(remoterun.TranscriptFiles)
	if keep != nil {
		var codexBase string
		if managedCodex {
			codexBase = codexRoot
		}
		puller := newTranscriptPuller(run, env.ReadFile, keep, codexBase, defaultTranscriptLimits)
		puller.start(ctx)
		// However the run ends, what its transcripts last became is read before its environment
		// is deleted.
		defer puller.finish(ctx)
		listTranscripts = puller.list
	}
	messages := remoterun.Messages(ctx, proc.Stdout(ctx), path.Join(RunDir, OutboxDir), readOutbox(env), outboxSegmentLimit)
	defer func() { _ = messages.Close() }()
	result, err := remoterun.Relay(ctx, in, started, listTranscripts, messages, proc.Input(ctx))
	if errors.Is(context.Cause(ctx), promptrun.ErrDetached) {
		r.detached = true
		r.output.stop()
		report("detached", "the caller detached, leaving the run running in environment "+env.ID(), r.attachment.data())
		return result, fmt.Errorf("substrate run %s: %w", run, promptrun.ErrDetached)
	}
	if ctx.Err() != nil {
		if killErr := proc.Kill(context.WithoutCancel(ctx)); killErr != nil {
			logger.Warnf("substrate run %s stopped, but killing it failed: %v", run, killErr)
		}
		report("stopped", "the run was stopped: "+context.Cause(ctx).Error(), map[string]any{"reason": context.Cause(ctx).Error()})
		return result, fmt.Errorf("substrate run %s stopped: %w", run, context.Cause(ctx))
	}
	if errors.Is(err, remoterun.ErrNoResult) {
		code, waitErr := proc.Wait(ctx)
		if waitErr == nil {
			report("exited", fmt.Sprintf("the run's program exited %d without a result", code), map[string]any{"code": code})
		}
		if waitErr != nil {
			return result, fmt.Errorf("substrate run %s ended without a result, and its exit code is unknown (%v); its output %s", run, waitErr, r.output.where())
		}
		return result, fmt.Errorf("substrate run %s exited %d without a result; its output %s", run, code, r.output.where())
	}
	into := r.attachment.Branch
	head, fetchErr := fetchCommits(ctx, env, r.attachment.Repository, run, into, start{base: r.attachment.Base, setup: r.attachment.Setup}, &result)
	if fetchErr != nil {
		return result, errors.Join(err, fetchErr)
	}
	if head != "" {
		report("commits", "brought the run's commits back on "+into+" at "+head, map[string]any{"branch": into, "head": head})
	}
	return result, err
}

// release ends what r's run held, once its caller is done with it, unless the caller detached: an
// environment created for the run is deleted, and a kept one left running for the next run. It
// then waits for the run's output to be copied.
func (s *substrateSandbox) release(ctx context.Context, r *running) {
	defer r.output.wait()
	if r.detached {
		return
	}
	if s.options.keep {
		r.report("kept", "left environment "+r.env.ID()+" running for the next run", map[string]any{"environment": r.env.ID()})
		return
	}
	if err := r.env.Delete(context.WithoutCancel(ctx)); err != nil {
		logger.Warnf("substrate run %s ended, but deleting its environment failed, so it is left behind until it is deleted by hand: %v", r.run, err)
		r.report("delete-failed", "deleting environment "+r.env.ID()+" failed, so it is left behind until it is swept",
			map[string]any{"environment": r.env.ID(), "error": err.Error()})
		return
	}
	r.report("deleted", "deleted environment "+r.env.ID(), map[string]any{"environment": r.env.ID()})
}

// managesCodex reports whether spec's run gets the backend's managed Codex login.
func (s *substrateSandbox) managesCodex(spec api.Spec) bool {
	return s.options.codex != nil && spec.Provider == api.OpenAI && (spec.Mode == api.ModeAgent || spec.Mode == api.ModeCLI)
}

// reporter reports what happens to a run's environment to in's OnEnvironmentEvent, when set.
func reporter(in promptrun.Input) func(kind, message string, data map[string]any) {
	return func(kind, message string, data map[string]any) {
		if in.OnEnvironmentEvent != nil {
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: kind, Message: message, Data: data})
		}
	}
}

// Attachment is where a run lives, which RunRemote reports as the data of its `attached`
// environment event once the run's program starts, before it relays any of the run's messages: what
// a caller needs to take the run over once the caller that started it is gone.
type Attachment struct {
	// Run names the run: its environment, when captain named it, branch and log.
	Run string `json:"run"`
	// Environment and Process are the run's environment and its program's process in it.
	Environment string `json:"environment"`
	Process     string `json:"process"`
	// Repository is where the run's commits come back to, as Branch, from the commit the run
	// started at, Setup: Base with the caller's uncommitted work on top, or Base itself.
	Repository string `json:"repository"`
	Base       string `json:"base"`
	Setup      string `json:"setup"`
	Branch     string `json:"branch"`
}

// data is the attachment as an environment event's data.
func (a Attachment) data() map[string]any {
	return map[string]any{
		"run": a.Run, "environment": a.Environment, "process": a.Process,
		"repository": a.Repository, "base": a.Base, "setup": a.Setup, "branch": a.Branch,
	}
}

// environment is the run's environment: the one the caller keeps, opened with an empty run
// directory, or else one created for the run, after sweeping what earlier runs left behind when
// captain names it.
func (s *substrateSandbox) environment(ctx context.Context, client *substrate.Client, environment substrate.Environment, run string) (*substrate.Env, error) {
	if !s.options.keep {
		if s.options.environment == "" {
			s.sweepNow(ctx, client)
		}
		return client.Create(ctx, environment)
	}
	env, err := client.Open(ctx, environment)
	if err != nil {
		return nil, err
	}
	// An earlier run left its task, bundles and checkout in the run directory; what the
	// environment keeps for runs, such as caches, lives outside it.
	// Named relative to the root it runs in, which substratetest maps into its environment as it
	// maps a cwd.
	wipe, err := env.Start(ctx, substrate.Process{Command: []string{"rm", "-rf", "--", strings.TrimPrefix(RunDir, "/")}, Cwd: "/", Timeout: clearTimeout})
	if err != nil {
		return nil, fmt.Errorf("clear the run directory of kept environment %s for substrate run %s: %w", env.ID(), run, err)
	}
	code, err := wipe.Wait(ctx)
	if err == nil && code != 0 {
		err = fmt.Errorf("rm exited %d", code)
	}
	if err != nil {
		return nil, fmt.Errorf("clear the run directory of kept environment %s for substrate run %s: %w", env.ID(), run, err)
	}
	return env, nil
}

// clearTimeout is the longest clearing a kept environment's run directory may take.
const clearTimeout = 5 * time.Minute

// environmentPrefix starts the ID of every environment captain names, which a sweep deletes once
// it is older than the backend's maxLifetime. A caller that names its environments sweeps its own.
const environmentPrefix = "captain-run-"

// sweepInterval is how often runs of one backend sweep what earlier runs left behind.
const sweepInterval = 5 * time.Minute

// lastSweeps is when runs of each backend, by its substrate and atespace, last swept.
var lastSweeps sync.Map

// sweepNow sweeps the backend's environments left behind, unless a run of the backend swept in
// the last sweepInterval. A sweep that fails is a warning: the run goes on.
func (s *substrateSandbox) sweepNow(ctx context.Context, client *substrate.Client) {
	key := s.options.client.EnvAPI + "/" + s.options.client.Atespace
	now := time.Now()
	if last, ok := lastSweeps.Load(key); ok && now.Sub(last.(time.Time)) < sweepInterval {
		return
	}
	lastSweeps.Store(key, now)
	swept, err := client.Sweep(ctx, environmentPrefix, now.Add(-s.options.maxLifetime))
	if len(swept) > 0 {
		logger.Infof("deleted %d substrate environments left behind by runs older than %s: %s", len(swept), s.options.maxLifetime, strings.Join(swept, ", "))
	}
	if err != nil {
		logger.Warnf("sweep the substrate environments left behind: %v", err)
	}
}

// SweepBackend deletes the environments of the backend cfg selects that runs older than its
// maxLifetime left behind, and returns their IDs.
func SweepBackend(ctx context.Context, cfg api.SandboxConfig) ([]string, error) {
	options, err := decodeOptions(cfg)
	if err != nil {
		return nil, err
	}
	client, err := substrate.Dial(options.client)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.Sweep(ctx, environmentPrefix, time.Now().Add(-options.maxLifetime))
}

// runID names one run: its environment, branch and log.
func runID() (string, error) {
	id := make([]byte, 6)
	if _, err := rand.Read(id); err != nil {
		return "", fmt.Errorf("name a substrate run: %w", err)
	}
	return hex.EncodeToString(id), nil
}

// placement adds to data the worker, pool, node, worker pod and sandbox runtime substrate placed
// env's actor on, as it is now, and returns where that is for a person to read. An actor
// substrate can't say the placement of runs on all the same, so it adds nothing.
func placement(ctx context.Context, client *substrate.Client, env *substrate.Env, data map[string]any) string {
	actor, err := client.GetActor(ctx, env.ID())
	if err != nil {
		logger.Warnf("environment %s runs, but where substrate placed it is unknown: %v", env.ID(), err)
		return ""
	}
	for key, value := range map[string]string{
		"worker": actor.Worker, "pool": actor.Pool, "node": actor.Node,
		"workerPod": actor.WorkerPod, "workerNamespace": actor.WorkerNamespace, "sandboxRuntime": actor.SandboxRuntime,
	} {
		if value != "" {
			data[key] = value
		}
	}
	if actor.Worker == "" {
		return ""
	}
	return " on worker " + actor.Worker + ", node " + actor.Node
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// workspaceRef is the ref the caller's checkout goes out on, outside refs/heads so no branch
// list shows it while it exists.
func workspaceRef(run string) string { return "refs/captain/substrate/" + run }

// branch is where the run's commits come back to.
func branch(run string) string { return "captain/substrate/" + run }

// start is where a run starts: base, the caller's commit, and setup, the commit the run gets,
// which is base with the caller's uncommitted work on top, or base itself.
type start struct{ base, setup string }

// startingPoint is the repository the run's commits come back to and the commit the run starts
// from. A run from the backend's ref starts at that commit of dir's repository, which may be
// bare; any other run starts from dir's checkout as it is, uncommitted work included, which is
// left as it is.
func (s *substrateSandbox) startingPoint(ctx context.Context, dir, run string) (string, start, error) {
	if s.options.ref != "" {
		sha, err := gitOutput(ctx, dir, "rev-parse", "--verify", s.options.ref+"^{commit}")
		if err != nil {
			return "", start{}, fmt.Errorf("substrate run %s starts from %s, which %s doesn't have: %w", run, s.options.ref, dir, err)
		}
		return dir, start{base: sha, setup: sha}, nil
	}
	repo, err := gitOutput(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", start{}, fmt.Errorf("sandbox substrate runs a git checkout, or a commit named by the backend's ref: %w", err)
	}
	snapshot, err := gitagent.TakeSnapshot(ctx, repo, gitagent.SnapshotPolicy{})
	if err != nil {
		return "", start{}, fmt.Errorf("snapshot the checkout for substrate run %s: %w", run, err)
	}
	return repo, start{base: snapshot.Base, setup: snapshot.Commit}, nil
}

// bundleWorkspace bundles the commit the run starts from as workspaceRef(run), and returns the
// bundle's path.
func bundleWorkspace(ctx context.Context, repo, run string, start start, setup []string) (string, error) {
	ref := workspaceRef(run)
	refs, temporary, err := setupRefs(ctx, repo, run, setup)
	if err != nil {
		return "", err
	}
	temporary = append(temporary, ref)
	defer func() {
		for _, ref := range temporary {
			_, _ = gitOutput(context.WithoutCancel(ctx), repo, "update-ref", "-d", ref)
		}
	}()
	if _, err := gitOutput(ctx, repo, "update-ref", ref, start.setup); err != nil {
		return "", err
	}
	bundle, err := os.CreateTemp("", "captain-substrate-"+run+"-*.bundle")
	if err != nil {
		return "", err
	}
	_ = bundle.Close()
	if _, err := gitOutput(ctx, repo, append([]string{"bundle", "create", "-q", bundle.Name(), ref}, refs...)...); err != nil {
		_ = os.Remove(bundle.Name())
		return "", err
	}
	return bundle.Name(), nil
}

// setupNames are what the spec's setup checks out besides the workspace: the branch a worktree
// checks out, and the commit a new worktree branches from.
func setupNames(spec api.Spec) []string {
	if spec.Setup == nil || spec.Setup.Checkout == nil || spec.Setup.Checkout.Worktree == nil {
		return nil
	}
	worktree := spec.Setup.Checkout.Worktree
	var names []string
	if worktree.Branch != "" {
		names = append(names, "refs/heads/"+worktree.Branch)
	}
	if worktree.Base != "" {
		names = append(names, worktree.Base)
	}
	return names
}

// setupRefs are the refs that carry names into the bundle: a ref names itself, and a commit gets a
// temporary ref of its own, which the caller deletes. A name repo doesn't have is left out, for
// the run's setup to report.
func setupRefs(ctx context.Context, repo, run string, names []string) (refs, temporary []string, err error) {
	for i, name := range names {
		if _, err := gitOutput(ctx, repo, "rev-parse", "--verify", "--quiet", name+"^{commit}"); err != nil {
			continue
		}
		if full, err := gitOutput(ctx, repo, "rev-parse", "--symbolic-full-name", name); err == nil && strings.HasPrefix(full, "refs/") {
			refs = append(refs, full)
			continue
		}
		ref := fmt.Sprintf("refs/captain/substrate-setup/%s-%d", run, i)
		if _, err := gitOutput(ctx, repo, "update-ref", ref, name+"^{commit}"); err != nil {
			return nil, temporary, err
		}
		refs, temporary = append(refs, ref), append(temporary, ref)
	}
	return refs, temporary, nil
}

func writeFile(ctx context.Context, env *substrate.Env, name string, r io.Reader) error {
	return env.WriteFile(ctx, path.Join(RunDir, name), 0o644, r)
}

// writeWorkspace writes the workspace bundle into env, unless env holds a prepared checkout, and
// reports what the run starts from with written.
func (s *substrateSandbox) writeWorkspace(ctx context.Context, env *substrate.Env, bundle string, written map[string]any, report func(kind, message string, data map[string]any)) error {
	if s.options.prepared != "" {
		written["preparedWorkspace"] = s.options.prepared
		report("workspace", fmt.Sprintf("uses the workspace prepared at %s in environment %s, at %s", s.options.prepared, env.ID(), written["commit"]), written)
		return nil
	}
	if err := writeBundle(ctx, env, bundle); err != nil {
		return err
	}
	if info, err := os.Stat(bundle); err == nil {
		written["bundleBytes"] = info.Size()
	}
	report("workspace", fmt.Sprintf("wrote the workspace at %s into environment %s", written["commit"], env.ID()), written)
	return nil
}

func writeBundle(ctx context.Context, env *substrate.Env, bundle string) error {
	file, err := os.Open(bundle)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	return writeFile(ctx, env, WorkspaceBundle, file)
}

// readOutbox reads a file of the run's outbox from env, with one that is missing, which substrate
// says from the call or from the first read, as fs.ErrNotExist.
func readOutbox(env *substrate.Env) func(context.Context, string) (io.ReadCloser, error) {
	return func(ctx context.Context, name string) (io.ReadCloser, error) {
		file, err := env.ReadFile(ctx, name)
		if err != nil {
			return nil, notExist(err)
		}
		return outboxFile{file}, nil
	}
}

type outboxFile struct{ io.ReadCloser }

func (f outboxFile) Read(p []byte) (int, error) {
	n, err := f.ReadCloser.Read(p)
	return n, notExist(err)
}

// notExist is err, as fs.ErrNotExist too when substrate says the file isn't there.
func notExist(err error) error {
	if status.Code(err) == codes.NotFound {
		return fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return err
}

// fetchCommits fetches what the run committed into repo as branch into, points the result's
// workspace at that branch, and returns the branch's head. A run that committed nothing leaves no
// branch, and no head.
func fetchCommits(ctx context.Context, env *substrate.Env, repo, run, into string, start start, result *promptrun.Result) (string, error) {
	file, err := env.ReadFile(ctx, path.Join(RunDir, CommitsBundle))
	if err == nil {
		err = saveBundle(ctx, file, repo, run, into)
	}
	if status.Code(err) == codes.NotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("bring back the commits of substrate run %s: %w", run, err)
	}
	head, err := gitOutput(ctx, repo, "rev-parse", "refs/heads/"+into)
	if err != nil {
		return "", err
	}
	if result.Response == nil {
		result.Response = &api.Response{}
	}
	workspace := api.Workspace{}
	if result.Response.Workspace != nil {
		workspace = *result.Response.Workspace
	}
	worktree := api.WorktreeState{Repo: repo, Branch: into, Base: start.base, Setup: start.setup, Head: head}
	if workspace.Worktree != nil {
		// The run's setup made a worktree in the environment: the branch is where it branched
		// from and what setup put on it, which the run's commits came back with.
		worktree.Base, worktree.Setup = workspace.Worktree.Base, workspace.Worktree.Setup
	}
	workspace.Cwd, workspace.Repo, workspace.Worktree = repo, repo, &worktree
	result.Response.Workspace = &workspace
	return head, nil
}

// saveBundle fetches the commits bundle file holds into repo as branch into.
func saveBundle(ctx context.Context, file io.ReadCloser, repo, run, into string) error {
	defer func() { _ = file.Close() }()
	local, err := os.CreateTemp("", "captain-substrate-"+run+"-commits-*.bundle")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(local.Name()) }()
	_, err = io.Copy(local, file)
	if closeErr := local.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	_, err = gitOutput(ctx, repo, "fetch", "-q", local.Name(), "HEAD:refs/heads/"+into)
	return err
}

// logPath is where the run's stderr goes: beside the captain config, as git-agent's state is.
func logPath(run string) (string, error) {
	config, err := captainconfig.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(config), ".captain", "sandbox", "substrate", run, "agent.log"), nil
}

// outputLog copies a run's stderr to where its output goes until the process ends: to, the
// caller's, or else a log file of the run's own at path.
type outputLog struct {
	to   io.Writer
	path string
	done chan struct{}
	// stopCopy ends the copy before the process does, as when the caller detaches from the run.
	stopCopy context.CancelFunc
}

func (o *outputLog) copy(ctx context.Context, proc *substrate.Proc) error {
	to, closeTo := o.to, func() error { return nil }
	if to == nil {
		if err := os.MkdirAll(filepath.Dir(o.path), 0o755); err != nil {
			return err
		}
		file, err := os.Create(o.path)
		if err != nil {
			return err
		}
		to, closeTo = file, file.Close
	}
	o.done = make(chan struct{})
	copyCtx, stopCopy := context.WithCancel(context.WithoutCancel(ctx))
	o.stopCopy = stopCopy
	stderr := proc.Stderr(copyCtx)
	go func() {
		defer close(o.done)
		defer stopCopy()
		defer func() { _ = closeTo() }()
		defer func() { _ = stderr.Close() }()
		_, _ = io.Copy(to, stderr)
	}()
	return nil
}

// where says where the run's output went.
func (o *outputLog) where() string {
	if o.to != nil {
		return "went to the run's own log"
	}
	return "is in " + o.path
}

// stop ends the copy while the process runs on.
func (o *outputLog) stop() {
	if o.stopCopy != nil {
		o.stopCopy()
	}
}

// wait waits for the copy to finish, which it does once the process is gone or the copy is stopped.
func (o *outputLog) wait() {
	if o.done != nil {
		<-o.done
	}
}

// gitOutput runs git in dir with the caller's git environment scrubbed, as git-agent runs it. A git
// whose context ends, as a stopped or timed-out run's does, is asked to stop, so it removes the lock
// files it holds in serve's repository, and is killed only if it doesn't.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	commonsgit.StopOnCancel(cmd)
	cmd.Dir = dir
	cmd.Env = gitagent.ScrubGitEnv(os.Environ())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
