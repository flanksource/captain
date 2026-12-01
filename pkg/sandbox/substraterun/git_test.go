// Tests that a git substraterun runs on the host removes its lock files when its context ends, as a
// stopped or timed-out run ends it, rather than being killed with them left behind.
package substraterun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestACancelledGitRemovesItsLocks(t *testing.T) {
	// The editor below is git's only if no GIT_EDITOR overrides core.editor.
	t.Setenv("GIT_EDITOR", "")
	require.NoError(t, os.Unsetenv("GIT_EDITOR"))
	dir := t.TempDir()
	identity := []string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test"}
	run := func(args ...string) {
		t.Helper()
		_, err := gitOutput(context.Background(), dir, append(identity, args...)...)
		require.NoError(t, err)
	}
	run("init", "--quiet")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644))
	run("add", "a.txt")
	run("commit", "--quiet", "--message=a")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("b\n"), 0o644))

	// commit --all holds the index's lock while its editor runs, and this editor runs until the
	// test ends. It writes nothing to git's output, so git's exit alone ends gitOutput.
	editing, release := filepath.Join(dir, "editing"), filepath.Join(dir, "release")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o644) })
	editor := fmt.Sprintf("exec >/dev/null 2>&1; touch %q; while [ ! -e %q ]; do sleep 0.1; done #", editing, release)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := gitOutput(ctx, dir, append(identity, "-c", "core.editor="+editor, "commit", "--all")...)
		done <- err
	}()
	require.Eventually(t, func() bool { _, err := os.Stat(editing); return err == nil }, 10*time.Second, 50*time.Millisecond)
	lock := filepath.Join(dir, ".git", "index.lock")
	require.FileExists(t, lock)

	cancel()
	select {
	case err := <-done:
		require.Error(t, err, "the cancelled git is stopped")
	case <-time.After(15 * time.Second):
		t.Fatal("the cancelled git didn't stop")
	}
	assert.NoFileExists(t, lock, "a git stopped because its context ended removes its locks")
}
