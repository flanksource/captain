package state

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// ProcessKey matches the one-second precision of ps start times. A provider
// can switch sessions without restarting the process.
type ProcessKey struct {
	Provider string
	PID      int
	Started  int64
}

// ForProcesses returns the latest unended hook state for each sampled agent.
func (s Store) ForProcesses(keys map[ProcessKey]struct{}) (map[ProcessKey]State, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing session state: %w", err)
	}
	results := make(map[ProcessKey]State)
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !entry.Type().IsRegular() || validName("session id", id) != nil {
			continue
		}
		current, err := s.Load(id)
		if errors.Is(err, os.ErrNotExist) {
			continue // Reaped since ReadDir.
		}
		if err != nil {
			return nil, err
		}
		p := current.Process
		if p == nil || p.StartedAt.IsZero() || current.EndedAt != nil {
			continue
		}
		key := ProcessKey{Provider: current.Provider, PID: p.PID, Started: p.StartedAt.Unix()}
		if _, wanted := keys[key]; !wanted {
			continue
		}
		if current.SessionID != id {
			return nil, fmt.Errorf("session state %s contains mismatched ID %q", id, current.SessionID)
		}
		if prev, ok := results[key]; !ok || current.UpdatedAt.After(prev.UpdatedAt) {
			results[key] = current
		}
	}
	return results, nil
}
