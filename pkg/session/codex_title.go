package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/flanksource/captain/pkg/codexhome"
)

// Codex appends names and renames outside the rollout. Share one snapshot
// across monitor updates and full reads until the index changes.
var codexTitles struct {
	sync.Mutex
	file  os.FileInfo
	names map[string]string
}

// RefreshCodexTitle uses the rollout's own Codex home, including isolated runs.
// A rollout may predate its index entry or have been exported without an index.
func (s *Session) RefreshCodexTitle() error {
	if s.Source != "codex" || s.HistoryFile == "" {
		return nil
	}
	for dir := filepath.Dir(s.HistoryFile); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		switch filepath.Base(dir) {
		case "sessions", "archived_sessions":
			name, err := CodexThreadName(filepath.Dir(dir), firstNonEmpty(s.ProviderSessionID, s.ID))
			if err != nil {
				return err
			}
			if name != "" {
				s.Title = name
			}
			return nil
		}
	}
	return nil
}

// CodexThreadName also works before a live thread has written a rollout.
func CodexThreadName(home, id string) (string, error) {
	if home == "" {
		var err error
		home, err = codexhome.UserHome()
		if err != nil {
			return "", err
		}
	}
	names, err := codexThreadNames(filepath.Join(home, "session_index.jsonl"))
	return names[id], err
}

func codexThreadNames(path string) (map[string]string, error) {
	codexTitles.Lock()
	defer codexTitles.Unlock()
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if prev := codexTitles.file; prev != nil && os.SameFile(prev, info) && prev.Size() == info.Size() && prev.ModTime().Equal(info.ModTime()) {
		return codexTitles.names, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	names := make(map[string]string)
	decoder := json.NewDecoder(file)
	for {
		var entry struct {
			ID   string `json:"id"`
			Name string `json:"thread_name"`
		}
		if err := decoder.Decode(&entry); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode %s at offset %d: %w", path, decoder.InputOffset(), err)
		}
		if name := strings.TrimSpace(entry.Name); entry.ID != "" && name != "" {
			names[entry.ID] = name
		}
	}
	codexTitles.file, codexTitles.names = info, names
	return names, nil
}

// CodexThreadNames returns a private snapshot of the latest name for each thread.
func CodexThreadNames(home string) (map[string]string, error) {
	names, err := codexThreadNames(filepath.Join(home, "session_index.jsonl"))
	return maps.Clone(names), err
}
