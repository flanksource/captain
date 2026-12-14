package process

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
	clickyprocess "github.com/flanksource/clicky/process"
)

// Surface is the cmux pane an agent runs in; the session state file records the
// same shape.
type Surface = state.Surface

type Agent struct {
	Source        string
	PID           int
	PPID          int
	Status        string
	Active        bool
	CPUPercent    float64
	MemoryPercent float64
	RSSBytes      uint64
	StartedAt     *time.Time
	CWD           string
	Command       string
	Environment   map[string]string
	Surface       *Surface
}

func Discover(ctx context.Context) ([]Agent, error) {
	snapshot, err := clickyprocess.Discover(ctx, clickyprocess.SnapshotOptions{})
	if err != nil {
		return nil, err
	}
	agents := FromSnapshot(snapshot)
	pids := make([]int, 0, len(agents))
	for _, agent := range agents {
		pids = append(pids, agent.PID)
	}
	snapshot.PopulateEnvironments(ctx, pids, clickyprocess.EnvironmentOptions{
		Keys:     []string{"CLAUDE_CODE_SESSION_ID", "CLAUDE_PID", "CLAUDE_CONFIG_DIR", "CODEX_THREAD_ID", "CODEX_HOME"},
		Prefixes: []string{"CMUX_", "AGENT_BROWSER_"},
	})
	snapshot.PopulateWorkingDirectories(ctx, pids)
	return FromSnapshot(snapshot), nil
}

func FromSnapshot(snapshot *clickyprocess.Snapshot) []Agent {
	if snapshot == nil {
		return nil
	}
	var agents []Agent
	for _, process := range snapshot.All() {
		source := Source(process.Command)
		if source == "" {
			continue
		}
		agents = append(agents, agentFrom(process, source))
	}
	return agents
}

// agentFrom projects one sampled process onto an Agent under a caller-chosen
// source, which is how discovery (agents only) and inspection (any named PID)
// share one projection without sharing their inclusion rule.
func agentFrom(process clickyprocess.Process, source string) Agent {
	return Agent{
		Source: source, PID: process.PID, PPID: process.PPID,
		Status: process.Status, Active: process.Active,
		CPUPercent: process.CPUPercent, MemoryPercent: process.MemoryPercent,
		RSSBytes:  process.RSSBytes,
		StartedAt: process.StartedAt, CWD: process.CWD, Command: process.Command,
		Environment: process.Environment, Surface: state.SurfaceFromEnvironment(process.Environment),
	}
}

func Source(command string) string {
	lower := strings.ToLower(command)
	fields := strings.Fields(lower)
	if len(fields) == 0 || strings.Contains(fields[0], "claude.app/") || strings.Contains(fields[0], "codex.app/") {
		return ""
	}
	name := strings.TrimSuffix(executableName(lower), ".exe")
	if name == "node" || name == "bun" {
		if len(fields) < 2 {
			return ""
		}
		script := strings.Trim(fields[1], `"'`)
		switch {
		case strings.HasSuffix(script, "/@anthropic-ai/claude-code/cli.js"), filepath.Base(script) == "claude":
			name = "claude"
		case strings.HasSuffix(script, "/@openai/codex/bin/codex.js"), filepath.Base(script) == "codex":
			name = "codex"
		default:
			return ""
		}
	}
	switch {
	case name == "claude":
		return "claude"
	case name == "codex", strings.HasPrefix(name, "codex-darwin-"), strings.HasPrefix(name, "codex-linux-"), strings.HasPrefix(name, "codex-win"):
		if commandNameMatches(lower, "mcp-server") || commandNameMatches(lower, "app-server") {
			return ""
		}
		return "codex"
	}
	return ""
}

func SessionIDFromCommand(command string) string {
	fields := strings.Fields(command)
	for index, field := range fields {
		for _, flag := range []string{"--session-id", "--resume"} {
			if field == flag && index+1 < len(fields) {
				return fields[index+1]
			}
			if value, found := strings.CutPrefix(field, flag+"="); found {
				return value
			}
		}
	}
	return ""
}

func IdentityFromEnvironment(environment map[string]string) (string, string) {
	if sessionID := environment["CLAUDE_CODE_SESSION_ID"]; sessionID != "" {
		return "claude", sessionID
	}
	if threadID := environment["CODEX_THREAD_ID"]; threadID != "" {
		return "codex", threadID
	}
	return "", ""
}

func executableName(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	return strings.Trim(filepath.Base(fields[0]), `"'`)
}

func commandNameMatches(command, name string) bool {
	for _, field := range strings.Fields(command) {
		base := strings.Trim(filepath.Base(field), `"'`)
		if base == name {
			return true
		}
	}
	return false
}
