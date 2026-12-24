package cli

import (
	"errors"
	"os"

	"github.com/flanksource/captain/pkg/session"
	sessionprocess "github.com/flanksource/captain/pkg/session/process"
)

func enrichProcessesFromOS(processes []agentProcess) error {
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return err
	}
	agents := make([]sessionprocess.Agent, len(processes))
	for i, p := range processes {
		agents[i] = p.identityAgent()
	}
	resolver := sessionprocess.Resolver{Store: store, OpenFiles: discoverOpenSessionFiles}
	identities, err := resolver.Resolve(agents)
	if err != nil {
		return err
	}
	for i, id := range identities {
		p := &processes[i]
		if p.Source != "claude" && p.Source != "codex" {
			continue
		}
		p.SessionID, p.SessionFile, p.CWD, p.Surface = id.SessionID, id.SessionFile, id.CWD, id.Surface
		p.Name, p.Title, p.LastActivity, p.AgentIDs = id.Name, id.Title, id.LastActivity, id.AgentIDs
		if p.Source == "codex" && p.SessionID != "" {
			if err := codexProcessTitle(p, id.Home); err != nil {
				return err
			}
		}
		if err := processActivity(p); err != nil {
			return err
		}
	}
	return nil
}

func processActivity(p *agentProcess) error {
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

func codexProcessTitle(p *agentProcess, home string) error {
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
