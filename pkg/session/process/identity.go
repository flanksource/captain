package process

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/session/state"
)

type Identity struct {
	Agent
	SessionID, SessionFile, Name, Title, Home, Evidence string
	AgentIDs                                            []string
	LastActivity                                        *time.Time
}

type Resolver struct {
	Store     state.Store
	OpenFiles func([]int) map[int][]string
	Monitor   bool
}

func (p Agent) DeclaredIdentity() (string, string) {
	if id := SessionIDFromCommand(p.Command); id != "" {
		return id, "argv"
	}
	var id string
	switch p.Source {
	case "codex":
		id = p.Environment["CODEX_THREAD_ID"]
	case "claude":
		if owner := p.Environment["CLAUDE_PID"]; owner == "" || owner == strconv.Itoa(p.PID) {
			id = p.Environment["CLAUDE_CODE_SESSION_ID"]
		}
	}
	if id != "" {
		return id, "environment"
	}
	return "", ""
}

func (p Agent) processKey() state.ProcessKey {
	key := state.ProcessKey{PID: p.PID, Provider: p.Source}
	if p.StartedAt != nil {
		key.Started = p.StartedAt.Unix()
	}
	return key
}

func (r *Resolver) Resolve(agents []Agent) ([]Identity, error) {
	keys := map[state.ProcessKey]struct{}{}
	for _, p := range agents {
		if p.StartedAt != nil {
			keys[p.processKey()] = struct{}{}
		}
	}
	hooks, err := r.Store.ForProcesses(keys)
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, p := range agents {
		if p.Source != "claude" && p.Source != "codex" {
			continue
		}
		if r.Monitor {
			if hooks[p.processKey()].Process != nil {
				continue
			}
			if p.Source == "claude" {
				if id, _ := p.DeclaredIdentity(); id != "" {
					continue
				}
			}
		}
		pids = append(pids, p.PID)
	}
	openFiles := r.OpenFiles
	if openFiles == nil {
		openFiles = OpenSessionFiles
	}
	files := openFiles(pids)
	results := make([]Identity, len(agents))
	for i, p := range agents {
		result := &results[i]
		result.Agent = p
		if err := r.resolve(result, hooks[p.processKey()], files[p.PID]); err != nil {
			return nil, fmt.Errorf("resolve %s pid %d: %w", p.Source, p.PID, err)
		}
	}
	return results, nil
}

func (r *Resolver) resolve(p *Identity, hook state.State, paths []string) error {
	if hook.Process != nil {
		p.Evidence = "hook"
		p.SessionID, p.Title, p.SessionFile = hook.SessionID, hook.Title, hook.TranscriptPath
		p.CWD = cmp.Or(p.CWD, hook.CWD)
		if hook.Surface != nil {
			p.Surface = hook.Surface
		}
		if hook.Turns != nil && !hook.Turns.LastTurnAt.IsZero() {
			p.LastActivity = &hook.Turns.LastTurnAt
		}
	}
	opens := collectOpenTranscripts(p.Source, paths)
	switch p.Source {
	case "claude":
		home := cmp.Or(p.Environment["CLAUDE_CONFIG_DIR"], os.Getenv("CLAUDE_CONFIG_DIR"), claude.GetClaudeHome())
		p.Home = home
		if err := readClaudeIdentity(p, home); err != nil {
			return err
		}
		if p.SessionID == "" {
			p.SessionID, p.Evidence = p.DeclaredIdentity()
		}
		if r.Monitor && p.SessionID != "" {
			return nil
		}
		if err := p.resolveClaudeSession(filepath.Join(home, "projects"), filterClaudeOwnTranscripts(opens, p.CWD, filepath.Join(home, "projects"))); err != nil {
			return err
		}
	case "codex":
		if err := r.resolveCodexSession(p, opens, hook.Codex); err != nil {
			return err
		}
	}
	return nil
}

func readClaudeIdentity(p *Identity, home string) error {
	if p.StartedAt == nil {
		return nil
	}
	native, err := claude.ReadLiveSession(home, state.Process{PID: p.PID, StartedAt: *p.StartedAt})
	if err != nil || native == nil {
		return err
	}
	if p.SessionID != "" && p.SessionID != native.SessionID {
		return nil
	}
	if p.SessionID == "" {
		p.Evidence = "native"
	}
	p.SessionID = native.SessionID
	p.CWD = cmp.Or(p.CWD, native.CWD)
	p.Title = cmp.Or(native.Name, p.Title)
	if native.NameSource == "user" {
		p.Name = native.Name
	}
	return nil
}

func (r *Resolver) resolveCodexSession(p *Identity, opens []openTranscript, captured *state.Codex) error {
	home := p.Environment["CODEX_HOME"]
	if captured != nil {
		home = cmp.Or(captured.Home, home)
	}
	p.Home = home
	if len(opens) > 0 {
		if err := p.resolveOpenCodex(opens); err != nil {
			return err
		}
	}
	if p.SessionID == "" {
		p.SessionID, p.Evidence = p.DeclaredIdentity()
	}
	if r.Monitor && p.SessionID != "" {
		return nil
	}
	if p.SessionFile == "" {
		id, path, err := history.FindCodexRollout(history.CodexRolloutQuery{
			Home: home, SessionID: p.SessionID, StartedAt: p.StartedAt, CWD: p.CWD,
		})
		if err != nil {
			return err
		}
		if id != "" {
			if p.SessionID == "" {
				p.Evidence = "startup"
			}
			p.SessionID, p.SessionFile = id, path
		}
	}
	return nil
}
