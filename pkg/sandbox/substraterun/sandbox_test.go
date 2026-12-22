// Tests a whole run on substrate against the in-process substrate, whose processes are real: the
// test binary is the environment's program, playing the run's side of the channel.
package substraterun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/flanksource/commons-db/shell"
	"github.com/flanksource/commons/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// asEnvironment makes the test binary the environment's program.
const asEnvironment = "SUBSTRATERUN_TEST_ENVIRONMENT"

func TestMain(m *testing.M) {
	if os.Getenv(asEnvironment) == "1" {
		if err := environment(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}
	// A git fetch starts a detached `git maintenance run --auto`, which can still be repacking a
	// test's repository when its temporary directory is removed; the tests' git runs none.
	for key, value := range map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "maintenance.auto", "GIT_CONFIG_VALUE_0": "false"} {
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	}
	os.Exit(m.Run())
}

// environment is the run's side: it checks the workspace out, then does what the prompt says.
func environment() error {
	data, err := os.ReadFile(TaskFile)
	if err != nil {
		return err
	}
	var task Task
	if err := json.Unmarshal(data, &task); err != nil {
		return err
	}
	if task.Prepared != nil {
		return reportPrepared(task)
	}
	fmt.Fprintln(os.Stderr, "checking out", task.Ref)
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := checkOutWorkspace(context.Background(), dir, filepath.Join(dir, "src"), task.Ref); err != nil {
		return err
	}
	serve, err := remoterun.Outbox(filepath.Join(dir, OutboxDir), os.Stdout, os.Stdin)
	if err != nil {
		return err
	}
	spec := task.Job.Input(filepath.Join(RunDir, "src")).Resolved.Spec
	if spec.Sandbox == nil || spec.Sandbox.Mode != api.SandboxOff || spec.Sandbox.Within != api.SandboxSubstrate || spec.Sandbox.Backend != "" {
		return fmt.Errorf("the environment is the run's boundary, so the run in it is unsandboxed within substrate, but its sandbox is %+v", spec.Sandbox)
	}
	switch spec.Prompt.User {
	case "rotate Codex login":
		if os.Getenv("CODEX_HOME") != "/tmp/captain-codex/.codex" {
			return errors.New("missing isolated Codex home")
		}
		// The test guest maps absolute paths under its root, which RunDir is in.
		login := filepath.Join(strings.TrimSuffix(dir, filepath.FromSlash(RunDir)), os.Getenv("CODEX_HOME"), "auth.json")
		data, err := os.ReadFile(login)
		if err != nil {
			return err
		}
		next := strings.NewReplacer("previous", "rotated", "first", "second").Replace(string(data))
		if err := os.WriteFile(login, []byte(next), 0600); err != nil {
			return err
		}
		return serve.Send(remoterun.ResultMessage(promptrun.Result{Passed: true}, nil))
	case "exit without a result":
		fmt.Fprintln(os.Stderr, "the agent crashed")
		os.Exit(3)
	case "hang":
		_ = serve.Send(remoterun.StartedMessage(spec))
		time.Sleep(time.Minute)
	case "echo what the setup names":
		checkout := spec.Setup.Checkout.Worktree
		var found []string
		for _, name := range []string{"refs/heads/" + checkout.Branch, checkout.Base} {
			out, err := exec.Command("git", "-C", "src", "rev-parse", "--verify", name+"^{commit}").Output()
			if err != nil {
				return fmt.Errorf("the environment doesn't have %s, which the run's setup names", name)
			}
			found = append(found, strings.TrimSpace(string(out)))
		}
		return serve.Send(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: strings.Join(found, " ")}, Passed: true}, nil))
	case "echo the run's environment":
		return serve.Send(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: os.Getenv("GAVEL_RUN_ID")}, Passed: true}, nil))
	case "echo the host's data":
		return serve.Send(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: string(task.Job.Host)}, Passed: true}, nil))
	}
	if err := serve.Send(remoterun.StartedMessage(spec)); err != nil {
		return err
	}
	if err := serve.Send(remoterun.EventMessage(1, api.Event{Kind: api.EventText, Text: "fixing"})); err != nil {
		return err
	}
	reply, err := serve.Call(remoterun.ToolCallMessage("todo_search", map[string]any{"query": "build"}))
	if err != nil {
		return err
	}
	if spec.Prompt.User == "fix the build after a pause" {
		// The run goes on once its caller says so, whether or not a caller is relaying it then.
		for {
			if _, err := os.Stat("continue"); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		second, err := serve.Call(remoterun.ToolCallMessage("todo_search", map[string]any{"query": "after the pause"}))
		if err != nil {
			return err
		}
		reply.Output = append(append(reply.Output, " and "...), second.Output...)
	}
	dirty := []byte("no work in progress")
	if spec.Prompt.User != "fix the build without the caller's work" {
		if dirty, err = os.ReadFile("src/dirty.txt"); err != nil {
			return fmt.Errorf("the caller's uncommitted work didn't come along: %w", err)
		}
	} else if _, err := os.Stat("src/dirty.txt"); err == nil {
		return errors.New("the caller's uncommitted work came along on a run from a commit")
	}
	if err := os.WriteFile("src/fixed.txt", []byte("fixed\n"), 0o644); err != nil {
		return err
	}
	if err := git("src", "add", "fixed.txt"); err != nil {
		return err
	}
	if err := git("src", "commit", "-q", "-m", "fix the build"); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(CommitsBundle), 0o755); err != nil {
		return err
	}
	if err := git("src", "bundle", "create", "-q", "../"+CommitsBundle, "HEAD", "^"+task.Ref); err != nil {
		return err
	}
	// The agent's transcript, which the caller reads from the environment once it is listed.
	home := os.Getenv("HOME")
	transcript := filepath.Join(home, ".claude", "projects", "-tmp-captain-run-src", "session-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		return err
	}
	if err := (&transcriptWatcher{home: home, send: serve.Send}).sync(); err != nil {
		return err
	}
	text := fmt.Sprintf("fixed after %s, with %s", reply.Output, strings.TrimSpace(string(dirty)))
	response := &api.Response{Text: text}
	if spec.Prompt.User == "fix the build in a setup worktree" {
		start, err := exec.Command("git", "-C", "src", "rev-parse", task.Ref).Output()
		if err != nil {
			return err
		}
		sha := strings.TrimSpace(string(start))
		response.Workspace = &api.Workspace{Worktree: &api.WorktreeState{
			Repo: filepath.Join(RunDir, "src"), Path: filepath.Join(RunDir, "worktree"), Branch: "run", Base: sha, Setup: sha, Head: sha,
		}}
	}
	return serve.Send(remoterun.ResultMessage(promptrun.Result{Response: response, Passed: true}, nil))
}

// reportPrepared answers a run in a prepared workspace with the checkout its task names and whether
// a workspace bundle came along anyway.
func reportPrepared(task Task) error {
	_, err := os.Stat(WorkspaceBundle)
	report, err := json.Marshal(map[string]any{"prepared": task.Prepared, "bundle": err == nil})
	if err != nil {
		return err
	}
	return remoterun.Stdio(os.Stdout, os.Stdin).Send(remoterun.ResultMessage(promptrun.Result{Response: &api.Response{Text: string(report)}, Passed: true}, nil))
}

func git(dir string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-c", "user.name=agent", "-c", "user.email=agent@example.com"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return nil
}

// fixture is a caller's checkout, with a commit and uncommitted work, and a substrate backend
// whose environment runs this test binary.
type fixture struct {
	server *substratetest.Server
	repo   string
	head   string
	config api.SandboxConfig
}

func newFixture(t testing.TB) fixture {
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = caller\n\temail = caller@example.com\n"), 0o644))
	repo := t.TempDir()
	run := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "README.md"), []byte("the repo\n"), 0o644))
	run("add", "README.md")
	run("commit", "-q", "-m", "first")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "dirty.txt"), []byte("work in progress\n"), 0o644))

	server := substratetest.Start(t)
	options := server.Options()
	executable, err := os.Executable()
	require.NoError(t, err)
	return fixture{server: server, repo: repo, head: run("rev-parse", "HEAD"), config: api.SandboxConfig{
		Kind: api.SandboxSubstrate, Name: "test-substrate",
		Options: map[string]any{
			"envAPI": options.EnvAPI, "control": options.Control, "template": "captain-runner",
			"command": []any{"env", asEnvironment + "=1", executable},
		},
	}}
}

// captureLog sends the global logger to the returned buffer for the rest of t, so the lines a
// test expects are asserted instead of printed.
func captureLog(t *testing.T) *strings.Builder {
	var buf strings.Builder
	previous := logger.StandardLogger()
	logger.Use(&buf)
	t.Cleanup(func() { logger.SetLogger(previous) })
	return &buf
}

func (f fixture) client(t *testing.T) *substrate.Client {
	client, err := substrate.Dial(f.server.Options())
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func (f fixture) git(t *testing.T, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", f.repo}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func (f fixture) input(prompt string) promptrun.Input {
	spec := api.Spec{Model: api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeCLI}, Prompt: api.Prompt{User: prompt}}
	spec.SetCwd(f.repo)
	spec.Sandbox = &api.SandboxRef{Mode: api.SandboxSubstrate, Backend: f.config.Name}
	config := f.config
	return promptrun.Input{
		Resolved: api.ResolvedSpec{Spec: spec},
		Config:   ai.Config{SandboxSelection: &config},
		Timeout:  time.Minute,
	}
}

func TestAWholeRunOnSubstrateComesBackAsABranch(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	var events []ai.Event
	in.OnEvent = func(_ int, event ai.Event) { events = append(events, event) }
	in.Config.Tools = []api.ToolDefinition{{Name: "todo_search", DefaultPermission: api.ToolPolicyAllow, Handler: func(_ context.Context, input map[string]any) (any, error) {
		return map[string]any{"found": input["query"]}, nil
	}}}

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, `fixed after {"found":"build"}, with work in progress`, result.Response.Text)
	assert.Equal(t, []ai.Event{{Kind: ai.EventText, Text: "fixing"}}, events)

	require.NotNil(t, result.Response.Workspace)
	worktree := result.Response.Workspace.Worktree
	require.NotNil(t, worktree)
	assert.Regexp(t, `^captain/substrate/[0-9a-f]{12}$`, worktree.Branch)
	assert.Equal(t, f.repo, worktree.Repo)
	assert.Equal(t, f.head, worktree.Base)
	assert.Equal(t, f.git(t, "rev-parse", worktree.Branch), worktree.Head)
	assert.Equal(t, "fix the build", f.git(t, "log", "-1", "--format=%s", worktree.Branch), "the agent's commit is the branch's tip")
	assert.Equal(t, worktree.Setup, f.git(t, "rev-parse", worktree.Branch+"~1"), "on the snapshot of the caller's work")
	assert.Equal(t, f.head, f.git(t, "rev-parse", worktree.Setup+"~1"), "which is on the caller's HEAD")
	assert.Equal(t, "fixed", f.git(t, "show", worktree.Branch+":fixed.txt"))
	assert.Equal(t, "work in progress", f.git(t, "show", worktree.Branch+":dirty.txt"), "the run started from the caller's uncommitted work")

	assert.Equal(t, f.head, f.git(t, "rev-parse", "HEAD"), "the caller's checkout is left as it was")
	assert.Equal(t, "?? dirty.txt", f.git(t, "status", "--porcelain"))
	assert.Empty(t, f.git(t, "for-each-ref", "refs/captain"), "the ref the workspace went out on is gone")
	assert.Len(t, f.server.Deleted(), 1, "the environment is deleted")
	transcript, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-tmp-captain-run-src", "session-1.jsonl"))
	require.NoError(t, err, "the run's transcript, read from its environment, is kept where the agent would keep it here")
	assert.Equal(t, `{"type":"user"}`+"\n", string(transcript))
}

func TestAWholeRunReportsWhatHappensToItsEnvironment(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	var events []promptrun.EnvironmentEvent
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) { events = append(events, event) }

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	kinds := make([]string, len(events))
	for index, event := range events {
		kinds[index] = event.Kind
		assert.NotEmpty(t, event.Message, event.Kind)
	}
	require.Equal(t, []string{"created", "workspace", "attached", "commits", "deleted"}, kinds)
	environment := events[0].Data["environment"]
	assert.Regexp(t, `^captain-run-[0-9a-f]{12}$`, environment)
	assert.Equal(t, "ate-env", events[0].Data["atespace"])
	assert.Equal(t, "captain-runner", events[0].Data["template"])
	worktree := result.Response.Workspace.Worktree
	assert.Equal(t, worktree.Setup, events[1].Data["commit"], "the run starts from the snapshot of the caller's work")
	assert.Greater(t, events[1].Data["bundleBytes"], int64(0))
	attachment := events[2].Data
	run := strings.TrimPrefix(environment.(string), "captain-run-")
	assert.Equal(t, run, attachment["run"])
	assert.Equal(t, environment, attachment["environment"])
	assert.NotEmpty(t, attachment["process"], "the process a caller takes the run over through")
	assert.Equal(t, f.repo, attachment["repository"])
	assert.Equal(t, worktree.Base, attachment["base"])
	assert.Equal(t, worktree.Setup, attachment["setup"])
	assert.Equal(t, worktree.Branch, attachment["branch"])
	assert.Equal(t, map[string]any{"branch": worktree.Branch, "head": worktree.Head}, events[3].Data)
	assert.Equal(t, environment, events[4].Data["environment"])
}

func TestTheRunsAttachmentIsReportedBeforeAnyOfItsMessages(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	var order []string
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) { order = append(order, event.Kind) }
	in.OnEvent = func(int, ai.Event) { order = append(order, "message") }

	_, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	attached, message := slices.Index(order, "attached"), slices.Index(order, "message")
	require.GreaterOrEqual(t, attached, 0, "%v", order)
	require.GreaterOrEqual(t, message, 0, "%v", order)
	assert.Less(t, attached, message, "a caller keeps the attachment before it handles the run's first message")
}

func TestAWholeRunReportsWhereItsEnvironmentRuns(t *testing.T) {
	f := newFixture(t)
	f.server.Placement = substrate.Actor{
		Worker: "worker-a", Pool: "gvisor-pool", Node: "node-a",
		WorkerPod: "worker-a-pod", WorkerNamespace: "ate-system", SandboxRuntime: "gvisor",
	}
	in := f.input("fix the build")
	var created promptrun.EnvironmentEvent
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		if event.Kind == "created" {
			created = event
		}
	}

	_, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	environment, _ := created.Data["environment"].(string)
	assert.Equal(t, map[string]any{
		"environment": environment, "atespace": "ate-env", "template": "captain-runner",
		"spiffeID": substrate.SPIFFEID("ate-env", environment),
		"worker":   "worker-a", "pool": "gvisor-pool", "node": "node-a",
		"workerPod": "worker-a-pod", "workerNamespace": "ate-system", "sandboxRuntime": "gvisor",
	}, created.Data)
	assert.Equal(t, "created environment "+environment+" on worker worker-a, node node-a", created.Message)
}

// A host whose template mounts external volumes registers what they serve under the actor's UID,
// which only exists once the run's environment is created.
func TestAWholeRunCallsBeforeEnvironmentBeforeItsActorResumes(t *testing.T) {
	f := newFixture(t)
	client, err := substrate.Dial(f.server.Options())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	in := f.input("fix the build")
	var uids []string
	var seen []substrate.Actor
	in.BeforeEnvironment = func(ctx context.Context, actorUID string) error {
		uids = append(uids, actorUID)
		actors, err := client.ListActors(ctx, "ate-env")
		seen = append(seen, actors...)
		return err
	}

	_, err = promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	require.Len(t, seen, 1)
	assert.Equal(t, []string{seen[0].UID}, uids)
	assert.Equal(t, "suspended", seen[0].State, "the actor hasn't run yet")
}

func TestARunWhoseBeforeEnvironmentFailsNeverRuns(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.BeforeEnvironment = func(context.Context, string) error { return errors.New("gavel-proxy refused the actor") }
	var events []promptrun.EnvironmentEvent
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) { events = append(events, event) }

	_, err := promptrun.Run(t.Context(), in)
	require.ErrorContains(t, err, "gavel-proxy refused the actor")
	assert.Empty(t, events, "no environment was started")
	assert.Len(t, f.server.Deleted(), 1, "the actor is deleted")
}

func TestARunThatEndsWithoutAResultReportsItsExit(t *testing.T) {
	f := newFixture(t)
	in := f.input("exit without a result")
	var exits []promptrun.EnvironmentEvent
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		if event.Kind == "exited" {
			exits = append(exits, event)
		}
	}

	_, err := promptrun.Run(t.Context(), in)
	require.Error(t, err)
	require.Len(t, exits, 1)
	assert.Equal(t, 3, exits[0].Data["code"])
}

func TestATranscriptIsKeptOnlyUnderItsAgentsDirectory(t *testing.T) {
	home := "/home/me"
	path, err := transcriptPath(home, "codex", "2026/11/04/rollout-1.jsonl")
	require.NoError(t, err)
	assert.Equal(t, "/home/me/.codex/sessions/2026/11/04/rollout-1.jsonl", path)
	path, err = transcriptPath(home, "api", "0b4c4a8e-6a1b-4d0e-9a4c-2f3d0c1b2a3e.jsonl")
	require.NoError(t, err)
	assert.Equal(t, "/home/me/.captain/transcripts/api/0b4c4a8e-6a1b-4d0e-9a4c-2f3d0c1b2a3e.jsonl", path,
		"an API-mode transcript the environment wrote is kept where captain writes its own")
	for _, tc := range []struct{ source, name, want string }{
		{"gemini", "a.jsonl", `transcript source "gemini" is not api, claude or codex`},
		{"claude", "../../.ssh/authorized_keys.jsonl", `transcript name "../../.ssh/authorized_keys.jsonl" must be a relative .jsonl path inside claude's transcripts`},
		{"claude", "/etc/passwd.jsonl", `transcript name "/etc/passwd.jsonl" must be a relative .jsonl path inside claude's transcripts`},
		{"claude", "notes.txt", `transcript name "notes.txt" must be a relative .jsonl path inside claude's transcripts`},
	} {
		_, err := transcriptPath(home, tc.source, tc.name)
		assert.EqualError(t, err, tc.want)
	}
}

func TestTheEnvironmentListsTheAPIModeTranscriptsItWrote(t *testing.T) {
	home := t.TempDir()
	written := filepath.Join(home, ".captain", "transcripts", "api", "judge-1.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(written), 0o755))
	require.NoError(t, os.WriteFile(written, []byte("{}\n"), 0o600))
	var listed []remoterun.TranscriptFiles
	watcher := &transcriptWatcher{home: home, send: func(message remoterun.Message) error {
		listed = append(listed, *message.Transcripts)
		return nil
	}}
	require.NoError(t, watcher.sync())
	require.Len(t, listed, 1)
	assert.Equal(t, home, listed[0].Home)
	require.Len(t, listed[0].Files, 1)
	assert.Equal(t, "api", listed[0].Files[0].Source)
	assert.Equal(t, "judge-1.jsonl", listed[0].Files[0].Name)
	assert.Equal(t, int64(3), listed[0].Files[0].Size)
}

// environmentLog is the environment's output that err points at, for a failed run's message.
func environmentLog(err error) string {
	match := regexp.MustCompile(`its output is in (\S+)$`).FindStringSubmatch(fmt.Sprint(err))
	if match == nil {
		return ""
	}
	log, _ := os.ReadFile(match[1])
	return "the environment's output:\n" + string(log)
}

func TestARunThatEndsWithoutAResultSaysWhereItsOutputIs(t *testing.T) {
	f := newFixture(t)

	_, err := promptrun.Run(t.Context(), f.input("exit without a result"))
	require.Error(t, err)
	match := regexp.MustCompile(`^substrate run [0-9a-f]{12} exited 3 without a result; its output is in (\S+)$`).FindStringSubmatch(err.Error())
	require.NotNil(t, match, err.Error())
	log, readErr := os.ReadFile(match[1])
	require.NoError(t, readErr)
	assert.Contains(t, string(log), "the agent crashed")
	assert.Len(t, f.server.Deleted(), 1)
}

func TestAStoppedRunIsKilledAndItsEnvironmentDeleted(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(2*time.Second, cancel)

	begun := time.Now()
	_, err := promptrun.Run(ctx, f.input("hang"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "context canceled")
	assert.Less(t, time.Since(begun), 30*time.Second, "the run's process was killed, not waited out")
	assert.Len(t, f.server.Deleted(), 1)
}

func TestADetachedRunIsLeftRunningInItsEnvironment(t *testing.T) {
	f := newFixture(t)
	in := f.input("hang")
	ctx, detach := context.WithCancelCause(t.Context())
	var events []promptrun.EnvironmentEvent
	var attachment map[string]any
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		events = append(events, event)
		if event.Kind == "attached" {
			attachment = event.Data
			time.AfterFunc(time.Second, func() { detach(promptrun.ErrDetached) })
		}
	}

	begun := time.Now()
	_, err := promptrun.Run(ctx, in)
	require.Error(t, err)
	assert.ErrorIs(t, err, promptrun.ErrDetached)
	assert.Less(t, time.Since(begun), 30*time.Second, "detaching doesn't wait for the run")
	assert.Empty(t, f.server.Deleted(), "the environment is left for a caller to take the run over in")
	require.NotNil(t, attachment)
	assert.Equal(t, "detached", events[len(events)-1].Kind)
	assert.Equal(t, attachment["environment"], events[len(events)-1].Data["environment"])

	env, err := f.client(t).Open(t.Context(), substrate.Environment{ID: attachment["environment"].(string)})
	require.NoError(t, err)
	waitCtx, stopWaiting := context.WithTimeout(t.Context(), 3*time.Second)
	defer stopWaiting()
	_, err = env.Process(attachment["process"].(string)).Wait(waitCtx)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "the run's program still runs")
}

func TestARunStoppedForAnyOtherReasonIsStillKilledAndDeleted(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancelCause(t.Context())
	in := f.input("hang")
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		if event.Kind == "attached" {
			time.AfterFunc(time.Second, func() { stop(errors.New("the user stopped it")) })
		}
	}

	_, err := promptrun.Run(ctx, in)
	require.Error(t, err)
	assert.NotErrorIs(t, err, promptrun.ErrDetached)
	assert.Contains(t, err.Error(), "the user stopped it")
	assert.Len(t, f.server.Deleted(), 1)
}

func TestARunIsTakenOverFromItsAttachmentAndFinishes(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var queries []any
	tools := []api.ToolDefinition{{Name: "todo_search", DefaultPermission: api.ToolPolicyAllow, Handler: func(_ context.Context, input map[string]any) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		queries = append(queries, input["query"])
		return map[string]any{"found": input["query"]}, nil
	}}}

	// The caller that starts the run detaches once the run's first call is answered.
	first := f.input("fix the build after a pause")
	first.Config.Tools = slices.Clone(tools)
	ctx, detach := context.WithCancelCause(t.Context())
	var attachment json.RawMessage
	first.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		if event.Kind == "attached" {
			attachment, _ = json.Marshal(event.Data)
		}
	}
	first.Config.Tools[0].Handler = func(ctx context.Context, input map[string]any) (any, error) {
		time.AfterFunc(time.Second, func() { detach(promptrun.ErrDetached) })
		return tools[0].Handler(ctx, input)
	}
	_, err := promptrun.Run(ctx, first)
	require.ErrorIs(t, err, promptrun.ErrDetached)
	require.NotEmpty(t, attachment)

	// While no caller relays it, the run goes on and makes its second call.
	var where Attachment
	require.NoError(t, json.Unmarshal(attachment, &where))
	env, err := f.client(t).Open(t.Context(), substrate.Environment{ID: where.Environment})
	require.NoError(t, err)
	require.NoError(t, env.WriteFile(t.Context(), path.Join(RunDir, "continue"), 0o644, strings.NewReader("")))

	second := f.input("fix the build after a pause")
	second.Config.Tools = tools
	second.TakeOver = attachment
	var kinds []string
	second.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) { kinds = append(kinds, event.Kind) }
	result, err := promptrun.Run(t.Context(), second)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, `fixed after {"found":"build"} and {"found":"after the pause"}, with work in progress`, result.Response.Text)
	assert.Equal(t, []string{"taken-over", "commits", "deleted"}, kinds)
	worktree := result.Response.Workspace.Worktree
	require.NotNil(t, worktree)
	assert.Equal(t, where.Branch, worktree.Branch, "the run's commits come back where its first caller would have brought them")
	assert.Equal(t, f.head, worktree.Base)
	assert.Equal(t, "fixed", f.git(t, "show", worktree.Branch+":fixed.txt"))
	assert.Equal(t, []string{"ate-env/" + where.Environment}, f.server.Deleted())
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []any{"build", "build", "after the pause"}, queries,
		"the caller that takes the run over is handed the run's calls from its start, the call made while no caller relayed it among them")
}

func TestARunWhoseEnvironmentIsGoneCannotBeTakenOver(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.TakeOver = json.RawMessage(`{"run":"0123456789ab","environment":"captain-run-0123456789ab","process":"p-1","repository":"` + f.repo + `","base":"` + f.head + `","setup":"` + f.head + `","branch":"captain/substrate/0123456789ab"}`)

	_, err := promptrun.Run(t.Context(), in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "take over substrate run 0123456789ab: its environment captain-run-0123456789ab is gone")
}

func TestATakeOverWithoutAnAttachmentIsRefused(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.TakeOver = json.RawMessage(`{"run":"0123456789ab"}`)

	_, err := promptrun.Run(t.Context(), in)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "take over substrate run 0123456789ab: its attachment names no environment or process")
}

func TestACallersHooksWithoutTheirDataAreRefused(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Hooks = []any{struct{}{}}

	_, err := promptrun.Run(t.Context(), in)
	require.EqualError(t, err, `sandbox substrate runs the whole run in its environment, where the caller's hooks can't run; set Input.HostData for the environment's program to rebuild them from`)
	assert.Empty(t, f.server.Deleted(), "nothing was created")
}

func TestTheHostsDataReachesTheEnvironmentInPlaceOfItsHooks(t *testing.T) {
	f := newFixture(t)
	in := f.input("echo the host's data")
	in.Hooks = []any{struct{}{}}
	in.HostData = json.RawMessage(`{"todo":"todo-1"}`)

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.JSONEq(t, `{"todo":"todo-1"}`, result.Response.Text)
}

func TestARunNamedByItsCallerRunsInTheEnvironmentItNames(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Config.SandboxSelection.Options["environment"] = "gavel-run-1"

	_, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, []string{"ate-env/gavel-run-1"}, f.server.Deleted())
}

func TestARunFromACommitStartsThereInARepositoryWithoutACheckout(t *testing.T) {
	f := newFixture(t)
	bare := filepath.Join(t.TempDir(), "cache.git")
	out, err := exec.Command("git", "clone", "-q", "--bare", f.repo, bare).CombinedOutput()
	require.NoError(t, err, string(out))
	in := f.input("fix the build without the caller's work")
	in.Repo = bare
	in.Resolved.Spec.SetCwd(bare)
	in.Config.SandboxSelection.Options["ref"] = f.head

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	worktree := result.Response.Workspace.Worktree
	require.NotNil(t, worktree)
	assert.Equal(t, bare, worktree.Repo)
	assert.Equal(t, f.head, worktree.Base)
	assert.Equal(t, f.head, worktree.Setup, "nothing of the caller's checkout came along")
	show, err := exec.Command("git", "-C", bare, "show", "--name-only", "--format=", worktree.Branch).CombinedOutput()
	require.NoError(t, err, string(show))
	assert.Equal(t, "fixed.txt\n", string(show), "the run's commit is on the branch, in the bare repository")
}

// An environment whose template mounts a prepared workspace already holds the run's checkout, so
// only the task goes in.
func TestARunInAPreparedWorkspaceSendsTheTaskWithoutABundle(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build without the caller's work")
	options := in.Config.SandboxSelection.Options
	options["ref"] = f.head
	options["preparedWorkspace"] = "/workspace/src"
	options["prepare"] = []any{"gavel", "runner", "prepare", "--dir", "/workspace/src"}

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.JSONEq(t, fmt.Sprintf(`{"bundle": false, "prepared": {"dir": "/workspace/src", "commit": %q, "prepare": ["gavel", "runner", "prepare", "--dir", "/workspace/src"]}}`, f.head),
		result.Response.Text)
}

func TestARunsOutputGoesWhereItsCallerSays(t *testing.T) {
	f := newFixture(t)
	in := f.input("exit without a result")
	var output strings.Builder
	in.EnvironmentOutput = &output

	_, err := promptrun.Run(t.Context(), in)
	require.Error(t, err)
	assert.Regexp(t, `^substrate run [0-9a-f]{12} exited 3 without a result; its output went to the run's own log$`, err.Error())
	assert.Contains(t, output.String(), "the agent crashed")
	assert.NoDirExists(t, filepath.Join(os.Getenv("HOME"), ".captain", "sandbox", "substrate"), "no log file of its own")
}

func TestAResumedSessionIsRefused(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Resolved.Spec.SessionID = "session-1"

	_, err := promptrun.Run(t.Context(), in)
	require.ErrorContains(t, err, `sandbox substrate can't resume session session-1: no transcript of it is under `+os.Getenv("HOME"))

	// A caller that keeps its own transcripts must pass the session's: this home isn't read for it.
	transcript := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-elsewhere", "session-1.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(transcript), 0o755))
	require.NoError(t, os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o644))
	in.OnTranscript = func(string, string, []byte) {}
	_, err = promptrun.Run(t.Context(), in)
	require.EqualError(t, err, `sandbox substrate can't resume session session-1: its caller keeps the run's transcripts, so it must pass the session's as Input.SeedTranscripts`)
	assert.Empty(t, f.server.Deleted(), "nothing was created")
}

func TestARunLongerThanTheBackendsLifetimeIsRefused(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Config.SandboxSelection.Options["maxLifetime"] = "1m"
	in.Timeout = 2 * time.Minute

	_, err := promptrun.Run(t.Context(), in)
	require.Error(t, err)
	assert.Regexp(t, `^substrate run [0-9a-f]{12} may last 2m0s, longer than the backend's maxLifetime of 1m0s, after which its environment may be swept as left behind; shorten its timeout or raise maxLifetime$`, err.Error())
	assert.Empty(t, f.server.Deleted(), "nothing was created")
}

func TestARunSweepsWhatEarlierRunsLeftBehind(t *testing.T) {
	f := newFixture(t)
	client := f.client(t)
	for _, id := range []string{"captain-run-left", "captain-run-recent", "gavel-run-1"} {
		_, err := client.Create(t.Context(), substrate.Environment{ID: id})
		require.NoError(t, err)
	}
	f.server.Backdate("ate-env", "captain-run-left", time.Now().Add(-25*time.Hour))
	f.server.Backdate("ate-env", "gavel-run-1", time.Now().Add(-25*time.Hour))
	logged := captureLog(t)

	_, err := promptrun.Run(t.Context(), f.input("fix the build"))
	require.NoError(t, err, environmentLog(err))
	assert.Contains(t, logged.String(), "deleted 1 substrate environments left behind by runs older than 24h0m0s: captain-run-left")
	assert.Contains(t, f.server.Deleted(), "ate-env/captain-run-left", "older than the backend's maxLifetime")
	assert.NotContains(t, f.server.Deleted(), "ate-env/captain-run-recent", "still within its lifetime")
	assert.NotContains(t, f.server.Deleted(), "ate-env/gavel-run-1", "not captain's to sweep")
}

func TestSweepBackendDeletesTheBackendsLeftovers(t *testing.T) {
	f := newFixture(t)
	_, err := f.client(t).Create(t.Context(), substrate.Environment{ID: "captain-run-left"})
	require.NoError(t, err)
	f.server.Backdate("ate-env", "captain-run-left", time.Now().Add(-25*time.Hour))

	swept, err := SweepBackend(t.Context(), f.config)
	require.NoError(t, err)
	assert.Equal(t, []string{"captain-run-left"}, swept)
}

func TestARunWithASetupCheckoutIsHandedOverForTheEnvironmentToSetUp(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Resolved.Spec.Setup.Checkout = &shell.Checkout{Mode: shell.CheckoutLocal, Worktree: &shell.Worktree{Mode: shell.WorktreeNew}}

	_, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
}

func TestARunsOwnEnvironmentVariablesReachItsProcessOnly(t *testing.T) {
	f := newFixture(t)
	in := f.input("echo the run's environment")
	in.Config.SandboxSelection.Options["env"] = map[string]any{"GAVEL_RUN_ID": "run-1", "GAVEL_RUN_TOKEN": "a-run-token"}

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, "run-1", result.Response.Text)
}

func TestARunsSetupWorktreeKeepsWhereItBranchedFrom(t *testing.T) {
	f := newFixture(t)

	result, err := promptrun.Run(t.Context(), f.input("fix the build in a setup worktree"))
	require.NoError(t, err, environmentLog(err))
	worktree := result.Response.Workspace.Worktree
	require.NotNil(t, worktree)
	assert.Regexp(t, `^captain/substrate/[0-9a-f]{12}$`, worktree.Branch, "the branch is the one here")
	assert.Equal(t, f.repo, worktree.Repo)
	assert.Empty(t, worktree.Path, "the worktree was in the environment")
	assert.Equal(t, f.git(t, "rev-parse", worktree.Branch), worktree.Head)
	assert.Equal(t, f.git(t, "rev-parse", worktree.Branch+"~1"), worktree.Base, "where the setup worktree branched from, as the environment said")
	assert.Equal(t, worktree.Base, worktree.Setup)
}

func TestTheCommitsARunsSetupNamesGoWithTheWorkspace(t *testing.T) {
	f := newFixture(t)
	f.git(t, "branch", "feature")
	f.git(t, "commit", "-q", "--allow-empty", "-m", "not on any branch")
	loose := f.git(t, "rev-parse", "HEAD")
	f.git(t, "reset", "-q", "--hard", f.head)
	in := f.input("echo what the setup names")
	in.Resolved.Spec.Setup.Checkout = &shell.Checkout{Mode: shell.CheckoutLocal, Worktree: &shell.Worktree{Mode: shell.WorktreeBranch, Branch: "feature", Base: loose}}

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, f.head+" "+loose, result.Response.Text)
	assert.Empty(t, f.git(t, "for-each-ref", "refs/captain"), "the refs the commits went out on are gone")
}

func TestARunsCommitsComeBackOnTheBranchItsCallerNames(t *testing.T) {
	f := newFixture(t)
	in := f.input("fix the build")
	in.Config.SandboxSelection.Options["branch"] = "gavel/todo1234-run56789"

	result, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.Equal(t, "gavel/todo1234-run56789", result.Response.Workspace.Worktree.Branch)
	assert.Equal(t, "fix the build", f.git(t, "log", "-1", "--format=%s", "gavel/todo1234-run56789"))
}

func TestASeedTheRunLeavesAsItIsIsNeverListed(t *testing.T) {
	home := t.TempDir()
	seen, err := seedTranscripts(home, "", "session-1", []remoterun.Transcript{
		{Source: "claude", Name: "project/session-1.jsonl", Data: []byte("earlier\n")},
		{Source: "claude", Name: "project/session-1/subagents/agent-1.jsonl", Data: []byte("helper\n")},
	})
	require.NoError(t, err)
	var listed []remoterun.TranscriptFile
	watcher := &transcriptWatcher{home: home, seen: seen, send: func(message remoterun.Message) error {
		listed = append(listed, message.Transcripts.Files...)
		return nil
	}}

	require.NoError(t, watcher.sync())
	assert.Empty(t, listed, "the seeds are as the caller sent them")
	assert.Empty(t, watcher.all().Files)

	session := filepath.Join(home, ".claude", "projects", "project", "session-1.jsonl")
	require.NoError(t, os.WriteFile(session, []byte("earlier\nresumed\n"), 0o600))
	require.NoError(t, watcher.sync())
	require.Len(t, listed, 1)
	assert.Equal(t, "project/session-1.jsonl", listed[0].Name)
	all := watcher.all().Files
	require.Len(t, all, 1, "only the seed the run went on with goes back")
	assert.Equal(t, "project/session-1.jsonl", all[0].Name)
}
