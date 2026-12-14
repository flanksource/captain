package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/flanksource/commons/logger"
)

func (p agentProcess) processKey() state.ProcessKey {
	key := state.ProcessKey{PID: p.PID, Provider: p.Source}
	if p.StartedAt != nil {
		key.Started = p.StartedAt.Unix()
	}
	return key
}

func enrichProcessesFromOS(processes []agentProcess) error {
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return err
	}
	keys := make(map[state.ProcessKey]struct{})
	for _, p := range processes {
		if p.StartedAt != nil && (p.Source == "claude" || p.Source == "codex") {
			keys[p.processKey()] = struct{}{}
		}
	}
	hooks, err := store.ForProcesses(keys)
	if err != nil {
		return err
	}
	openFiles := discoverOpenSessionFiles(processIDs(processes))
	for i := range processes {
		p := &processes[i]
		if p.Source != "claude" && p.Source != "codex" {
			continue
		}
		hook := hooks[p.processKey()]
		if err := resolvePSSession(p, hook, openFiles[p.PID]); err != nil {
			return fmt.Errorf("resolve %s pid %d: %w", p.Source, p.PID, err)
		}
		logger.Debugf("ps %s pid=%d session=%s hook=%t transcript=%s", p.Source, p.PID, p.SessionID, hook.Process != nil, p.SessionFile)
	}
	return nil
}

func resolvePSSession(p *agentProcess, hook state.State, paths []string) error {
	if hook.Process != nil {
		p.SessionID, p.Title, p.SessionFile = hook.SessionID, hook.Title, hook.TranscriptPath
		p.CWD = firstNonEmpty(p.CWD, hook.CWD)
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
		home := firstNonEmpty(p.Environment["CLAUDE_CONFIG_DIR"], os.Getenv("CLAUDE_CONFIG_DIR"), claude.GetClaudeHome())
		if err := readClaudeIdentity(p, home); err != nil {
			return err
		}
		p.SessionID = firstNonEmpty(p.SessionID, declaredSessionID(p))
		if err := p.resolveClaudeSession(filepath.Join(home, "projects"), filterClaudeOwnTranscripts(opens, p.CWD)); err != nil {
			return err
		}
	case "codex":
		if err := resolveCodexSession(p, opens, hook.Codex); err != nil {
			return err
		}
	}
	if p.SessionFile == "" {
		return nil
	}
	info, err := os.Stat(p.SessionFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if mod := info.ModTime(); p.LastActivity == nil || mod.After(*p.LastActivity) {
		p.LastActivity = &mod
	}
	return nil
}

func readClaudeIdentity(p *agentProcess, home string) error {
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
	p.SessionID = native.SessionID
	p.CWD = firstNonEmpty(p.CWD, native.CWD)
	p.Title = firstNonEmpty(native.Name, p.Title)
	if native.NameSource == "user" {
		p.Name = native.Name
	}
	return nil
}

func resolveCodexSession(p *agentProcess, opens []openTranscript, captured *state.Codex) error {
	home := p.Environment["CODEX_HOME"]
	if captured != nil {
		home = firstNonEmpty(captured.Home, home)
	}
	if p.SessionID == "" && len(opens) > 0 {
		selectPrimaryTranscript(p, opens)
	} else if p.SessionID != "" {
		for _, open := range opens {
			if open.id == p.SessionID {
				p.SessionFile = firstNonEmpty(p.SessionFile, open.path)
				collectAgentIDs(p, opens)
				break
			}
		}
	}
	p.SessionID = firstNonEmpty(p.SessionID, declaredSessionID(p))
	if p.SessionFile == "" {
		id, path, err := history.FindCodexRollout(history.CodexRolloutQuery{
			Home: home, SessionID: p.SessionID, StartedAt: p.StartedAt, CWD: p.CWD,
		})
		if err != nil {
			return err
		}
		if id != "" {
			p.SessionID, p.SessionFile = id, path
		}
	}
	if p.SessionID == "" {
		return nil
	}
	if p.SessionFile == "" {
		title, err := session.CodexThreadName(home, p.SessionID)
		if err != nil {
			return err
		}
		p.Title = firstNonEmpty(title, p.Title)
		return nil
	}
	s := session.Session{ID: p.SessionID, Source: "codex", HistoryFile: p.SessionFile}
	if err := s.RefreshCodexTitle(); err != nil {
		return err
	}
	p.Title = firstNonEmpty(s.Title, p.Title)
	return nil
}
