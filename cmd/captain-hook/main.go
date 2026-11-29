// Command captain-hook is the receiver captain installs into Claude Code and
// codex hooks. It records the live session's state file and reports the event
// to captain serve. It links only pkg/session/hook and pkg/session/state, so it
// starts fast and needs no database on the agent's turn path.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/state"
)

func main() {
	os.Exit(run())
}

func run() int {
	dir, err := state.DefaultDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", hook.Binary, err)
		return 0
	}
	stdin := os.Stdin
	if info, err := stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		// A terminal is not a hook payload; never block waiting on one.
		stdin = nil
	}
	process := hook.Process{
		Args: os.Args[1:], Stdout: os.Stdout, Stderr: os.Stderr,
		Environment: environment(), ParentPID: os.Getppid(), Store: state.Store{Dir: dir},
	}
	if stdin != nil {
		process.Stdin = stdin
	} else {
		process.Stdin = strings.NewReader("")
	}
	return hook.Run(process)
}

func environment() map[string]string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}
