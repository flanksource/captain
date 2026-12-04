// Covers how the e2e suite picks the captain executable: a prebuilt release
// binary when CAPTAIN_TEST_BINARY names one, else the test binary itself.
package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCaptainBinaryUsesAPrebuiltOne(t *testing.T) {
	prebuilt := filepath.Join(t.TempDir(), "captain")
	if err := os.WriteFile(prebuilt, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(captainBinaryEnv, prebuilt)

	if got := resolveCaptainBinary(t); got != prebuilt {
		t.Errorf("resolveCaptainBinary() = %q, want the prebuilt binary %q", got, prebuilt)
	}
}

// A path that does not exist is a mistake in how the suite was invoked, not a
// reason to silently spend minutes rebuilding.
func TestCaptainBinaryRejectsAMissingPrebuiltPath(t *testing.T) {
	t.Setenv(captainBinaryEnv, filepath.Join(t.TempDir(), "absent"))

	if _, err := prebuiltCaptainBinary(); err == nil {
		t.Error("a prebuilt path that does not exist must be reported, not ignored")
	}
}

// Unset means the suite re-executes the test binary as captain, so `go test ./...`
// still works with no setup.
func TestCaptainBinaryDefaultsToTheTestBinary(t *testing.T) {
	t.Setenv(captainBinaryEnv, "")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := resolveCaptainBinary(t); got != self {
		t.Errorf("resolveCaptainBinary() = %q, want the test binary %q", got, self)
	}
}
