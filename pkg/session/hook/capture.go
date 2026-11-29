package hook

import (
	"fmt"
	"strconv"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
)

// Environment variables an agent exports to its hooks.
const (
	EnvClaudePID       = "CLAUDE_PID"
	EnvMessagingSocket = "CLAUDE_CODE_MESSAGING_SOCKET"
	EnvMessagingToken  = "CLAUDE_CODE_MESSAGING_TOKEN"
	EnvCodexHome       = "CODEX_HOME"
)

// Invocation is one hook run: the parsed event plus what the hook process can
// see of the agent that spawned it.
type Invocation struct {
	Event       Event
	Environment map[string]string
	// ParentPID is the hook's parent, the agent itself unless the agent exports
	// its own PID (claude's CLAUDE_PID survives an intermediate shell).
	ParentPID int
}

// AgentPID is the PID of the agent process the hook reports for.
func (inv Invocation) AgentPID() (int, error) {
	if inv.Event.Provider == "claude" {
		if raw := inv.Environment[EnvClaudePID]; raw != "" {
			pid, err := strconv.Atoi(raw)
			if err != nil || pid <= 0 {
				return 0, fmt.Errorf("invalid %s %q", EnvClaudePID, raw)
			}
			return pid, nil
		}
	}
	if inv.ParentPID <= 1 {
		return 0, fmt.Errorf("%s hook has no agent parent process", inv.Event.Provider)
	}
	return inv.ParentPID, nil
}

// Record writes what this invocation knows about the live session into its
// state file and returns the PID it attributed the event to. Every event
// refreshes the process, messaging socket and cmux surface, so a session's
// file reflects its process as of its latest hook.
func Record(store state.Store, inv Invocation) (int, error) {
	ev := inv.Event
	if ev.SessionID == "" {
		return 0, fmt.Errorf("%s %s hook payload has no session id", ev.Provider, ev.Event)
	}
	pid, err := inv.AgentPID()
	if err != nil {
		return 0, err
	}
	agent, err := state.CurrentProcess(pid)
	if err != nil {
		return 0, fmt.Errorf("%s %s hook: agent process: %w", ev.Provider, ev.Event, err)
	}
	agent.PPID = inv.ParentPID
	_, err = store.Update(ev.SessionID, func(s *state.State) error {
		applyEvent(s, inv, agent)
		return nil
	})
	return pid, err
}

func applyEvent(s *state.State, inv Invocation, agent state.Process) {
	ev, env := inv.Event, inv.Environment
	now := time.Now()
	s.Provider = ev.Provider
	if ev.CWD != "" {
		s.CWD = ev.CWD
	}
	if ev.TranscriptPath != "" {
		s.TranscriptPath = ev.TranscriptPath
	}
	s.Process = &agent
	s.Surface = mergeSurface(s.Surface, state.SurfaceFromEnvironment(env))
	switch ev.Provider {
	case "claude":
		s.Messaging = nil
		if env[EnvMessagingSocket] != "" && env[EnvMessagingToken] != "" {
			s.Messaging = &state.Messaging{Socket: env[EnvMessagingSocket], Token: env[EnvMessagingToken]}
		}
	case "codex":
		s.Codex = &state.Codex{Home: env[EnvCodexHome], ThreadID: ev.SessionID}
	}
	if s.Turns == nil {
		s.Turns = &state.Turns{}
	}
	s.Turns.LastEvent = ev.Event
	switch ev.Event {
	case "Stop", CodexEventTurnComplete:
		s.Turns.Count++
		s.Turns.LastTurnAt = now
	case "SessionStart":
		s.EndedAt = nil
	case "SessionEnd":
		s.EndedAt = &now
		s.Messaging = nil
		s.Waiter = nil
	}
}

// mergeSurface keeps the cmux tree's ref, title and workspace name, which the
// environment does not carry, while the pane stays the same.
func mergeSurface(previous, current *state.Surface) *state.Surface {
	if current == nil || previous == nil || previous.SurfaceID != current.SurfaceID {
		return current
	}
	current.SurfaceRef, current.Title, current.Workspace = previous.SurfaceRef, previous.Title, previous.Workspace
	return current
}
