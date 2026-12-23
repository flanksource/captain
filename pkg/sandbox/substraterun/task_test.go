// Tests RunTask with a host's program: the hooks the host rebuilds from the job's data run in the
// environment's checkout, and what they leave comes back with the run's commits.
package substraterun

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/agent"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
	"github.com/flanksource/commons-db/shell"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// answering answers every turn with text, as a model would.
type answering struct{ text string }

func (p answering) Execute(context.Context, ai.Request) (*ai.Response, error) {
	return &ai.Response{Text: p.text}, nil
}
func (p answering) GetModel() string        { return "claude-sonnet-5" }
func (p answering) GetRuntime() api.Runtime { return api.RuntimeOf(api.Anthropic, api.ModeAgent) }

// writesFile is a host's hook, rebuilt in the environment, that leaves a file in the checkout.
type writesFile struct{ path, content string }

func (h writesFile) Name() string { return "writes-file" }
func (h writesFile) PreRun(*agent.HookContext) error {
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return err
	}
	content := h.content
	if content == "" {
		content = "from the host's hook\n"
	}
	return os.WriteFile(h.path, []byte(content), 0o644)
}

func TestAHostsProgramRunsTheHooksItRebuildsInTheCheckout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := t.TempDir()
	git := func(dir string, args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=caller", "-c", "user.email=caller@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	git(repo, "init", "-q")
	git(repo, "commit", "-q", "--allow-empty", "-m", "first")
	const ref = "refs/captain/substrate/0123456789ab"
	git(repo, "update-ref", ref, "HEAD")
	dir := t.TempDir()
	git(repo, "bundle", "create", "-q", filepath.Join(dir, WorkspaceBundle), ref)

	spec := api.Spec{Model: api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeAgent}, Prompt: api.Prompt{User: "fix the build"}}
	spec.SetCwd(repo)
	spec.Sandbox = &api.SandboxRef{Mode: api.SandboxOff}
	job := remoterun.JobFor(promptrun.Input{Resolved: api.ResolvedSpec{Spec: spec}, Timeout: time.Minute}, json.RawMessage(`{"file":"hosted.txt"}`))
	job.Root = repo
	task, err := json.Marshal(Task{Job: job, Ref: ref})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, TaskFile), task, 0o644))

	var checkout string
	hostFor := func(job remoterun.Job, src string, call remoterun.HostCall) (remoterun.Host, error) {
		checkout = src
		assert.Equal(t, &api.SandboxRef{Mode: api.SandboxOff, Within: api.SandboxSubstrate}, job.Resolved.Spec.Sandbox)
		answer, err := call("greet", json.RawMessage(`"the environment"`))
		if err != nil {
			return remoterun.Host{}, err
		}
		var data struct{ File string }
		if err := json.Unmarshal(job.Host, &data); err != nil {
			return remoterun.Host{}, err
		}
		return remoterun.Host{Provider: answering{text: "fixed"}, Hooks: []any{
			writesFile{path: filepath.Join(src, data.File)},
			writesFile{path: filepath.Join(src, "greeting.json"), content: string(answer)},
			// Stands in for the agent's transcript.
			writesFile{path: filepath.Join(home, ".claude", "projects", "-tmp-captain-run-src", "session-1.jsonl")},
		}}, nil
	}
	stdoutR, stdoutW := io.Pipe()
	stdinR, stdinW := io.Pipe()
	ran := make(chan error, 1)
	// The run's directory is the program's working directory, as substrate starts it.
	t.Chdir(dir)
	go func() {
		ran <- RunTask(t.Context(), ".", stdoutW, stdinR, hostFor)
		_ = stdoutW.Close()
	}()
	in := promptrun.Input{HostCalls: map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){
		"greet": func(_ context.Context, data json.RawMessage) (json.RawMessage, error) {
			var who string
			if err := json.Unmarshal(data, &who); err != nil {
				return nil, err
			}
			return json.Marshal("hello " + who)
		},
	}}
	var listed []remoterun.TranscriptFiles
	result, err := remoterun.Relay(t.Context(), in, func(api.Spec) error { return nil }, func(files remoterun.TranscriptFiles) {
		listed = append(listed, files)
	}, outboxMessages(t, dir, stdoutR), stdinW)
	_ = stdinW.Close()
	require.NoError(t, err)
	require.NoError(t, <-ran)

	assert.Equal(t, "fixed", result.Response.Text)
	assert.Equal(t, filepath.Join(dir, "src"), checkout)
	assert.Equal(t, "greeting.json\nhosted.txt\n", git(checkout, "show", "--name-only", "--format=", "HEAD"), "the hooks' files came back in the run's commit")
	assert.Equal(t, `"hello the environment"`, git(checkout, "show", "HEAD:greeting.json"), "the host's program called its caller")
	assert.FileExists(t, filepath.Join(dir, CommitsBundle))
	require.Len(t, listed, 2, "the transcript as it changed, then every transcript with the result")
	for _, files := range listed {
		assert.Equal(t, home, files.Home)
		require.Len(t, files.Files, 1)
		file := files.Files[0]
		assert.Equal(t, "claude", file.Source)
		assert.Equal(t, "-tmp-captain-run-src/session-1.jsonl", file.Name)
		assert.Equal(t, int64(len("from the host's hook\n")), file.Size)
		assert.False(t, file.Modified.IsZero())
	}
}

func TestARunInASetupWorktreeBringsBackItsBranch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := t.TempDir()
	git := func(dir string, args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=caller", "-c", "user.email=caller@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
		return string(out)
	}
	git(repo, "init", "-q")
	git(repo, "commit", "-q", "--allow-empty", "-m", "first")
	const ref = "refs/captain/substrate/0123456789ab"
	git(repo, "update-ref", ref, "HEAD")
	dir := t.TempDir()
	git(repo, "bundle", "create", "-q", filepath.Join(dir, WorkspaceBundle), ref)

	spec := api.Spec{Model: api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeAgent}, Prompt: api.Prompt{User: "fix the build"}}
	spec.SetCwd(repo)
	spec.Setup.Checkout = &shell.Checkout{Mode: shell.CheckoutLocal, Worktree: &shell.Worktree{Mode: shell.WorktreeNew}}
	// The verify command stands in for the agent's edit, which it leaves uncommitted in the worktree.
	spec.Workflow = &api.Workflow{Verify: &api.Verify{Commands: []string{"echo Paris > answer.txt"}}}
	job := remoterun.JobFor(promptrun.Input{Resolved: api.ResolvedSpec{Spec: spec}, Timeout: time.Minute}, nil)
	job.Root = repo
	task, err := json.Marshal(Task{Job: job, Ref: ref})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, TaskFile), task, 0o644))

	hostFor := func(remoterun.Job, string, remoterun.HostCall) (remoterun.Host, error) {
		return remoterun.Host{Provider: answering{text: "fixed"}}, nil
	}
	stdoutR, stdoutW := io.Pipe()
	stdinR, stdinW := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		ran <- RunTask(t.Context(), dir, stdoutW, stdinR, hostFor)
		_ = stdoutW.Close()
	}()
	result, err := remoterun.Relay(t.Context(), promptrun.Input{}, func(api.Spec) error { return nil }, nil, outboxMessages(t, dir, stdoutR), stdinW)
	_ = stdinW.Close()
	require.NoError(t, err)
	require.NoError(t, <-ran)
	require.NotNil(t, result.Response.Workspace)
	require.NotNil(t, result.Response.Workspace.Worktree, "the run worked in a worktree")

	bundle := filepath.Join(dir, CommitsBundle)
	require.FileExists(t, bundle)
	fetched := t.TempDir()
	git(fetched, "init", "-q")
	git(fetched, "fetch", "-q", filepath.Join(dir, WorkspaceBundle), ref+":"+ref)
	git(fetched, "fetch", "-q", bundle, "HEAD:refs/heads/back")
	assert.Equal(t, "Paris\n", git(fetched, "show", "back:answer.txt"), "the worktree's work came back")
}

// preparedTask is a run's directory whose task names checkout, a repository with one commit,
// as the prepared workspace, at commit, or at that commit when commit is empty.
func preparedTask(t *testing.T, commit string, prepare []string) (dir, checkout, head string) {
	t.Setenv("HOME", t.TempDir())
	checkout = t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		out, err := exec.Command("git", append([]string{"-C", checkout, "-c", "user.name=gavel", "-c", "user.email=gavel@example.com"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	out, err := exec.Command("git", "-C", checkout, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	head = strings.TrimSpace(string(out))
	spec := api.Spec{Model: api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeAgent}, Prompt: api.Prompt{User: "fix the build"}}
	spec.SetCwd(checkout)
	job := remoterun.JobFor(promptrun.Input{Resolved: api.ResolvedSpec{Spec: spec}, Timeout: time.Minute}, nil)
	task, err := json.Marshal(Task{Job: job, Ref: "refs/captain/substrate/0123456789ab", Prepared: &PreparedCheckout{Dir: checkout, Commit: cmp.Or(commit, head), Prepare: prepare}})
	require.NoError(t, err)
	dir = t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, TaskFile), task, 0o644))
	return dir, checkout, head
}

// relayTask runs dir's task with hostFor, relaying it as its caller would.
func relayTask(t *testing.T, dir string, hostFor HostFor) (promptrun.Result, error) {
	stdoutR, stdoutW := io.Pipe()
	stdinR, stdinW := io.Pipe()
	ran := make(chan error, 1)
	go func() {
		ran <- RunTask(t.Context(), dir, stdoutW, stdinR, hostFor)
		_ = stdoutW.Close()
	}()
	result, err := remoterun.Relay(t.Context(), promptrun.Input{}, func(api.Spec) error { return nil }, nil, outboxMessages(t, dir, stdoutR), stdinW)
	_ = stdinW.Close()
	return result, errors.Join(err, <-ran)
}

func TestARunInAPreparedCheckoutPreparesItAndRunsThere(t *testing.T) {
	dir, checkout, head := preparedTask(t, "", []string{"sh", "-c", "echo generated > generated.txt"})
	var src string
	hostFor := func(_ remoterun.Job, at string, _ remoterun.HostCall) (remoterun.Host, error) {
		src = at
		return remoterun.Host{Provider: answering{text: "fixed"}, Hooks: []any{writesFile{path: filepath.Join(at, "hosted.txt")}}}, nil
	}

	result, err := relayTask(t, dir, hostFor)
	require.NoError(t, err)

	assert.Equal(t, "fixed", result.Response.Text)
	assert.Equal(t, checkout, src, "the run works in the prepared checkout, not one of its own")
	assert.NoDirExists(t, filepath.Join(dir, "src"))
	files, err := exec.Command("git", "-C", checkout, "show", "--name-only", "--format=", "HEAD").Output()
	require.NoError(t, err)
	assert.Equal(t, "generated.txt\nhosted.txt\n", string(files), "what prepare and the run left comes back in the run's commit")
	parent, err := exec.Command("git", "-C", checkout, "rev-parse", "HEAD^").Output()
	require.NoError(t, err)
	assert.Equal(t, head, strings.TrimSpace(string(parent)))
	assert.FileExists(t, filepath.Join(dir, CommitsBundle))
}

func TestAPreparedCheckoutAtAnotherCommitIsRefused(t *testing.T) {
	const want = "0123456789abcdef0123456789abcdef01234567"
	dir, checkout, head := preparedTask(t, want, nil)
	hostFor := func(remoterun.Job, string, remoterun.HostCall) (remoterun.Host, error) {
		return remoterun.Host{Provider: answering{text: "fixed"}}, nil
	}

	_, err := relayTask(t, dir, hostFor)
	require.Error(t, err)
	assert.Contains(t, err.Error(), fmt.Sprintf("the prepared checkout %s is at %s, not %s", checkout, head, want))
}

// outboxMessages are the messages the run in dir sends, read from its outbox as its caller reads
// them, by the segments stdout, the run's output, notes.
func outboxMessages(t *testing.T, dir string, stdout io.Reader) io.Reader {
	read := func(_ context.Context, path string) (io.ReadCloser, error) { return os.Open(path) }
	messages := remoterun.Messages(t.Context(), stdout, filepath.Join(dir, OutboxDir), read, outboxSegmentLimit)
	t.Cleanup(func() { _ = messages.Close() })
	return messages
}

func TestARunSendsItsMessagesThroughItsOutbox(t *testing.T) {
	dir, _, _ := preparedTask(t, "", nil)
	hostFor := func(remoterun.Job, string, remoterun.HostCall) (remoterun.Host, error) {
		return remoterun.Host{Provider: answering{text: "fixed"}}, nil
	}
	var stdout bytes.Buffer
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	require.NoError(t, RunTask(t.Context(), dir, &stdout, stdinR, hostFor))

	notes := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	require.NotEmpty(t, notes)
	for _, line := range notes {
		assert.Regexp(t, `^\{"kind":"segment","seq":\d+\}$`, line, "the run's output only notes its segments")
	}
	result, err := remoterun.Relay(t.Context(), promptrun.Input{}, func(api.Spec) error { return nil }, nil, outboxMessages(t, dir, &stdout), io.Discard)
	require.NoError(t, err)
	assert.Equal(t, "fixed", result.Response.Text)
}

func TestARunThatCannotMakeItsOutboxSendsWhyOnItsOutput(t *testing.T) {
	dir, _, _ := preparedTask(t, "", nil)
	// A file where the outbox would go.
	require.NoError(t, os.WriteFile(filepath.Join(dir, OutboxDir), nil, 0o600))
	hostFor := func(remoterun.Job, string, remoterun.HostCall) (remoterun.Host, error) {
		return remoterun.Host{Provider: answering{text: "fixed"}}, nil
	}
	var stdout bytes.Buffer
	require.ErrorContains(t, RunTask(t.Context(), dir, &stdout, strings.NewReader(""), hostFor), "make the run's outbox")

	_, err := remoterun.Relay(t.Context(), promptrun.Input{}, func(api.Spec) error { return nil }, nil, outboxMessages(t, dir, &stdout), io.Discard)
	require.ErrorContains(t, err, "make the run's outbox", "the caller learns why")
}
