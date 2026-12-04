package provider

import (
	"fmt"
	"os"
	"testing"
)

// TestMain runs the tests with the session state directory, where a bound
// codex thread records its control socket, in a short throwaway directory: the
// user's own cache stays untouched, and the test runner's temp dir is too long
// for a unix socket address.
func TestMain(m *testing.M) {
	os.Exit(runIsolated(m))
}

func runIsolated(m *testing.M) int {
	cache, err := os.MkdirTemp("/tmp", "cprov")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(cache)
	if err := os.Setenv("XDG_CACHE_HOME", cache); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}
