package monitor

import (
	"fmt"

	sessionprocess "github.com/flanksource/captain/pkg/session/process"
)

func (m *Monitor) identifyProcesses(processes []Process) ([]Process, error) {
	store, err := m.sessionState()
	if err != nil {
		return nil, err
	}
	resolver := sessionprocess.Resolver{Store: store, Monitor: true}
	agents := make([]sessionprocess.Agent, len(processes))
	for i, p := range processes {
		if p.StartedAt == nil || p.StartedAt.IsZero() {
			return nil, fmt.Errorf("missing process start time for pid %d", p.PID)
		}
		agents[i] = sessionprocess.Agent{Source: p.Source, PID: p.PID, StartedAt: p.StartedAt, Command: p.Command, CWD: p.CWD, Environment: p.Environment}
	}
	ids, err := resolver.Resolve(agents)
	if err != nil {
		return nil, err
	}
	winners := map[[2]string]int{}
	for i, id := range ids {
		if id.SessionID == "" {
			continue
		}
		key := [2]string{id.Source, id.SessionID}
		if j, ok := winners[key]; !ok || preferred(id, ids[j]) {
			winners[key] = i
		}
	}
	result := make([]Process, 0, len(ids))
	for i, id := range ids {
		if id.SessionID != "" && winners[[2]string{id.Source, id.SessionID}] != i {
			continue
		}
		p := processes[i]
		p.liveSessionID, p.evidence, p.CWD = id.SessionID, id.Evidence, id.CWD
		p.home = id.Home
		if id.Evidence == "startup" || id.Evidence == "open" || id.Evidence == "project" {
			p.transcript = id.SessionFile
		}
		if id.SessionID == "" {
			log.Debugf("unresolved %s pid=%d", p.Source, p.PID)
		}
		result = append(result, p)
	}
	return result, nil
}

func preferred(a, b sessionprocess.Identity) bool {
	rank := map[string]int{"hook": 6, "native": 5, "open": 4, "argv": 3, "environment": 2, "startup": 1, "project": 1}
	if a.Source == "claude" {
		rank["open"], rank["argv"], rank["environment"] = 2, 4, 3
	}
	if rank[a.Evidence] != rank[b.Evidence] {
		return rank[a.Evidence] > rank[b.Evidence]
	}
	if !a.StartedAt.Equal(*b.StartedAt) {
		return a.StartedAt.Before(*b.StartedAt)
	}
	return a.PID < b.PID
}
