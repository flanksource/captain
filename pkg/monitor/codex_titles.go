package monitor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/codexhome"
	"github.com/flanksource/captain/pkg/session"
)

// Codex writes renames independently of rollouts, including for closed sessions.
func (m *Monitor) followCodexTitles(ctx context.Context) {
	seen := map[string]os.FileInfo{}
	ticker := time.NewTicker(m.cfg.ProcessInterval)
	defer ticker.Stop()
	for {
		roots, err := codexhome.SessionRoots()
		if err != nil {
			log.Warnf("Codex session roots: %v", err)
		}
		for _, root := range roots {
			home := filepath.Dir(root)
			if err := m.syncCodexTitles(ctx, home, seen); err != nil && ctx.Err() == nil {
				log.Warnf("Codex thread names in %s: %v", home, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Monitor) syncCodexTitles(ctx context.Context, home string, seen map[string]os.FileInfo) error {
	info, err := os.Stat(filepath.Join(home, "session_index.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		delete(seen, home)
		return nil
	}
	if err != nil {
		return err
	}
	if prev := seen[home]; prev != nil && os.SameFile(prev, info) && prev.Size() == info.Size() && prev.ModTime().Equal(info.ModTime()) {
		return nil
	}
	names, err := session.CodexThreadNames(home)
	if err != nil {
		return err
	}
	if err := m.db.SyncCodexTitles(ctx, m.cfg.HostID, names); err != nil {
		return err
	}
	seen[home] = info
	return nil
}
