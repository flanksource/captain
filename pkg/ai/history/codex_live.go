package history

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/codexhome"
)

type CodexRolloutQuery struct {
	Home, SessionID, CWD string
	StartedAt            *time.Time
}

// FindCodexRollout uses an exact thread ID when known. A TUI using a shared
// app server may hold no open rollout. Only associate it with a unique root
// created in its working directory during startup.
func FindCodexRollout(q CodexRolloutQuery) (id, path string, err error) {
	if q.SessionID == "" && (q.StartedAt == nil || q.CWD == "") {
		return "", "", nil
	}
	roots := []string{filepath.Join(q.Home, "sessions")}
	if q.Home == "" {
		roots, err = codexhome.SessionRoots()
		if err != nil {
			return "", "", err
		}
	}
	for _, root := range roots {
		paths, err := q.candidates(root)
		if err != nil {
			return "", "", err
		}
		for _, candidate := range paths {
			meta, err := ReadCodexSessionMeta(candidate)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", "", err
			}
			if meta == nil || meta.ID == "" {
				continue
			}
			if q.SessionID != "" {
				if meta.ID == q.SessionID {
					return meta.ID, candidate, nil
				}
				continue
			}
			if meta.IsFork() || meta.CWD != q.CWD || (meta.Originator != "" && meta.Originator != "codex-tui") {
				continue
			}
			if id != "" {
				return "", "", nil
			}
			id, path = meta.ID, candidate
		}
	}
	return id, path, nil
}

func (q CodexRolloutQuery) candidates(root string) ([]string, error) {
	if q.SessionID != "" {
		if filepath.Base(q.SessionID) != q.SessionID || strings.ContainsAny(q.SessionID, "*?[\\") {
			return nil, nil
		}
		return filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*-"+q.SessionID+".jsonl"))
	}
	// The filename uses local creation time. The first event may be written
	// much later when the user submits the first prompt.
	start := q.StartedAt.Local().Truncate(time.Second)
	end := start.Add(10 * time.Second)
	const prefix = "rollout-2006-01-02T15-04-05-"
	lower, upper := start.Format(prefix), end.Format(prefix)
	var paths []string
	for day := start; ; day = end {
		dir := filepath.Join(root, day.Format("2006/01/02"))
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasSuffix(name, ".jsonl") && name >= lower && name < upper {
				paths = append(paths, filepath.Join(dir, name))
			}
		}
		if day.Day() == end.Day() {
			break
		}
	}
	return paths, nil
}
