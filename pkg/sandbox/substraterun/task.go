// The environment's side of a whole run on substrate, for the program the substrate sandbox
// starts there: it checks the caller's workspace out, runs the job, and sends back the run.
package substraterun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/promptrun/remoterun"
)

// HostFor is what a host's program adds to a run, built from the run's job with its checkout at
// src: the hooks it rebuilds from the job's Host data, and the tools that run beside them, which
// may use call to ask the run's caller for what only the caller can do.
type HostFor func(job remoterun.Job, src string, call remoterun.HostCall) (remoterun.Host, error)

// RunTask runs the task in dir, the run's directory, with out and in as its channel to the
// caller: its messages go to the outbox in dir/OutboxDir, which out notes. It checks the task's
// workspace out in dir/src, or prepares the checkout the environment already holds when the task
// names one, runs the job there with what hostFor adds, commits what the run left uncommitted,
// bundles what the run committed into CommitsBundle, and sends the run's result last. A run that
// can't start sends why as its result; one that can't make its outbox sends why on out itself.
// RunTask returns the run's error, after sending it.
func RunTask(ctx context.Context, dir string, out io.Writer, in io.Reader, hostFor HostFor) error {
	// Git runs in the checkout, so the run's directory must not be relative to where this runs.
	dir, err := filepath.Abs(dir)
	var serve remoterun.Serve
	if err == nil {
		serve, err = remoterun.Outbox(filepath.Join(dir, OutboxDir), out, in)
	}
	if err != nil {
		return errors.Join(err, remoterun.Stdio(out, in).Send(remoterun.ResultMessage(promptrun.Result{}, err)))
	}
	task, src, host, err := prepareTask(ctx, dir, hostFor, serve.HostCall)
	if err != nil {
		return errors.Join(err, serve.Send(remoterun.ResultMessage(promptrun.Result{}, err)))
	}
	finished, transcripts, err := executeListingTranscripts(ctx, task, src, host, serve)
	if err != nil {
		return err
	}
	runErr := finished.Err
	if err := bundleCommits(ctx, dir, src, task.Ref, finished.Result); err != nil {
		runErr = errors.Join(runErr, err)
	}
	result := remoterun.ResultMessage(finished.Result, runErr)
	result.Transcripts = transcripts
	if err := serve.Send(result); err != nil {
		return errors.Join(runErr, fmt.Errorf("send the run's result to its caller: %w", err))
	}
	return runErr
}

// executeListingTranscripts executes task's job from the session transcripts it seeds, listing
// the transcripts its agent writes as they change and once more after it ends, and returns every
// transcript listed, for the run's result. A listing that can't be sent is written to stderr, the
// environment's log: the run stands without it, and the caller still reads what the result lists.
// A run that can't be seeded can't resume its session, so it doesn't start.
func executeListingTranscripts(ctx context.Context, task Task, src string, host remoterun.Host, serve remoterun.Serve) (remoterun.Finished, *remoterun.TranscriptFiles, error) {
	job := task.Job
	home, err := os.UserHomeDir()
	if err != nil && len(task.Seeds) > 0 {
		return remoterun.Finished{}, nil, errors.Join(err, serve.Send(remoterun.ResultMessage(promptrun.Result{}, err)))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "the run's transcripts can't be listed: %v\n", err)
		finished, err := remoterun.Execute(ctx, job, src, host, serve)
		return finished, nil, err
	}
	var codexBase string
	if os.Getenv("CODEX_HOME") == codexHome {
		codexBase = codexRoot
	}
	seen, err := seedTranscripts(home, codexBase, job.Resolved.Spec.SessionID, task.Seeds)
	if err != nil {
		return remoterun.Finished{}, nil, errors.Join(err, serve.Send(remoterun.ResultMessage(promptrun.Result{}, err)))
	}
	watcher := &transcriptWatcher{home: home, codexBase: codexBase, send: serve.Send, seen: seen}
	listing, stop := context.WithCancel(ctx)
	listed := make(chan struct{})
	go func() {
		defer close(listed)
		watcher.every(listing, transcriptInterval, os.Stderr)
	}()
	finished, err := remoterun.Execute(ctx, job, src, host, serve)
	stop()
	<-listed
	if syncErr := watcher.sync(); syncErr != nil {
		fmt.Fprintln(os.Stderr, syncErr)
	}
	all := watcher.all()
	return finished, &all, err
}

// prepareTask reads dir's task, checks its workspace out, and builds what the host adds to it.
func prepareTask(ctx context.Context, dir string, hostFor HostFor, call remoterun.HostCall) (Task, string, remoterun.Host, error) {
	var task Task
	data, err := os.ReadFile(filepath.Join(dir, TaskFile))
	if err != nil {
		return task, "", remoterun.Host{}, fmt.Errorf("read the substrate run's task: %w", err)
	}
	if err := json.Unmarshal(data, &task); err != nil {
		return task, "", remoterun.Host{}, fmt.Errorf("decode the substrate run's task: %w", err)
	}
	// The runner knows its isolation boundary. Keep that local context out of the task protocol.
	if ref := task.Job.Resolved.Spec.Sandbox; ref != nil && ref.Mode == api.SandboxOff {
		ref.Within = api.SandboxSubstrate
	}
	src := filepath.Join(dir, "src")
	if task.Prepared != nil {
		src = task.Prepared.Dir
	}
	host, err := hostFor(task.Job, src, call)
	if err != nil {
		return task, "", remoterun.Host{}, err
	}
	if task.Prepared != nil {
		return task, src, host, usePreparedCheckout(ctx, *task.Prepared, task.Ref)
	}
	return task, src, host, checkOutWorkspace(ctx, dir, src, task.Ref)
}

// usePreparedCheckout puts the prepared checkout on a branch of its own at its commit, which ref
// names for the run's commits to be bundled on top of, and runs its prepare command there. A
// checkout at another commit is refused: the run would start from what its caller didn't ask for.
func usePreparedCheckout(ctx context.Context, prepared PreparedCheckout, ref string) error {
	head, err := gitOutput(ctx, prepared.Dir, "rev-parse", "HEAD")
	if err != nil {
		return fmt.Errorf("read the prepared checkout %s: %w", prepared.Dir, err)
	}
	if head != prepared.Commit {
		return fmt.Errorf("the prepared checkout %s is at %s, not %s, the commit the run starts from", prepared.Dir, head, prepared.Commit)
	}
	if _, err := gitOutput(ctx, prepared.Dir, "update-ref", ref, head); err != nil {
		return err
	}
	if _, err := gitOutput(ctx, prepared.Dir, "switch", "-q", "-C", "substrate-run", ref); err != nil {
		return err
	}
	if len(prepared.Prepare) == 0 {
		return nil
	}
	// The program's stdout is the run's channel to its caller, so what prepare says goes to
	// stderr, the environment's log.
	cmd := exec.CommandContext(ctx, prepared.Prepare[0], prepared.Prepare[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = prepared.Dir, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("prepare the checkout %s with %s: %w", prepared.Dir, strings.Join(prepared.Prepare, " "), err)
	}
	return nil
}

// checkOutWorkspace checks ref out of the workspace bundle into src, on a branch of its own. It
// keeps every ref the bundle carries: ref, which the run's commits are bundled on top of, and the
// branches and commits the run's setup names.
func checkOutWorkspace(ctx context.Context, dir, src, ref string) error {
	if _, err := gitOutput(ctx, dir, "init", "-q", src); err != nil {
		return err
	}
	if _, err := gitOutput(ctx, src, "fetch", "-q", "--update-head-ok", filepath.Join(dir, WorkspaceBundle), "refs/*:refs/*"); err != nil {
		return err
	}
	_, err := gitOutput(ctx, src, "switch", "-q", "-c", "substrate-run", ref)
	return err
}

// bundleCommits commits what the run left uncommitted, and bundles what it committed on top of ref.
// The run's work is in src, or in the worktree its setup made, whose branch src then checks out.
// A run that committed nothing leaves no bundle.
func bundleCommits(ctx context.Context, dir, src, ref string, result promptrun.Result) error {
	run := strings.TrimPrefix(ref, "refs/captain/substrate/")
	worktree := setupWorktree(result)
	if worktree == nil {
		if err := commitLeftovers(ctx, src, run); err != nil {
			return err
		}
	} else {
		if _, err := os.Stat(worktree.Path); err == nil && !worktree.Removed {
			if err := commitLeftovers(ctx, worktree.Path, run); err != nil {
				return err
			}
		}
		if worktree.Branch == "" || worktree.BranchDeleted {
			return nil
		}
		if _, err := gitOutput(ctx, src, "switch", "-q", "--detach", worktree.Branch); err != nil {
			return err
		}
	}
	committed, err := gitOutput(ctx, src, "rev-list", "--count", ref+"..HEAD")
	if err != nil {
		return err
	}
	if committed == "0" {
		return nil
	}
	bundle := filepath.Join(dir, CommitsBundle)
	if err := os.MkdirAll(filepath.Dir(bundle), 0o755); err != nil {
		return err
	}
	_, err = gitOutput(ctx, src, "bundle", "create", "-q", bundle, "HEAD", "^"+ref)
	return err
}

// setupWorktree is the worktree the run's setup made, when it made one.
func setupWorktree(result promptrun.Result) *api.WorktreeState {
	if result.Response == nil || result.Response.Workspace == nil {
		return nil
	}
	return result.Response.Workspace.Worktree
}

// commitLeftovers commits what run left uncommitted in tree.
func commitLeftovers(ctx context.Context, tree, run string) error {
	if _, err := gitOutput(ctx, tree, "add", "-A"); err != nil {
		return err
	}
	staged, err := gitOutput(ctx, tree, "diff", "--cached", "--name-only")
	if err != nil || staged == "" {
		return err
	}
	_, err = gitOutput(ctx, tree, "-c", "user.name=captain", "-c", "user.email=captain@substrate.invalid", "commit", "-q", "-m",
		"captain: the work substrate run "+run+" left uncommitted")
	return err
}
