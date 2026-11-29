package main

import (
	"os/exec"
	"strings"
	"testing"
)

// captain-hook runs on every agent hook, so it must stay small and quick to
// start: it may link only the standard library, golang.org/x/sys and captain's
// two leaf session packages.
func TestCaptainHookDependencies(t *testing.T) {
	output, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, output)
	}
	allowed := map[string]bool{
		"github.com/flanksource/captain/cmd/captain-hook":  true,
		"github.com/flanksource/captain/pkg/session/hook":  true,
		"github.com/flanksource/captain/pkg/session/state": true,
	}
	var offenders []string
	for _, pkg := range strings.Fields(string(output)) {
		first := strings.SplitN(pkg, "/", 2)[0]
		if !strings.Contains(first, ".") || strings.HasPrefix(pkg, "golang.org/x/sys/") || allowed[pkg] {
			continue
		}
		offenders = append(offenders, pkg)
	}
	if len(offenders) > 0 {
		t.Fatalf("captain-hook links non-leaf packages: %v", offenders)
	}
}
