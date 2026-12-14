package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
)

// LiveSession is the public identity subset of Claude's sessions/<pid>.json.
type LiveSession struct {
	PID        int    `json:"pid"`
	ProcStart  string `json:"procStart"`
	StartedAt  int64  `json:"startedAt"`
	SessionID  string `json:"sessionId"`
	CWD        string `json:"cwd"`
	Name       string `json:"name"`
	NameSource string `json:"nameSource"`
}

func ReadLiveSession(home string, process state.Process) (*LiveSession, error) {
	path := filepath.Join(home, "sessions", strconv.Itoa(process.PID)+".json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var current LiveSession
	if err := json.Unmarshal(raw, &current); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if current.PID != process.PID || current.SessionID == "" {
		return nil, nil
	}
	// procStart is ps lstart, whereas startedAt is the JS launch time in ms.
	start := process.StartedAt
	if current.ProcStart != "" {
		if current.ProcStart != start.Local().Format(time.ANSIC) && current.ProcStart != start.UTC().Format(time.ANSIC) {
			return nil, nil
		}
	} else if current.StartedAt == 0 || time.UnixMilli(current.StartedAt).Unix() != start.Unix() {
		return nil, nil
	}
	return &current, nil
}
