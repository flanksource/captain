// Package state keeps the live-process facts and links captain knows about one
// agent session in a small JSON file under the user cache directory, plus a
// file-based inbox of messages waiting for that session.
//
// cmd/captain-hook links this package into every agent hook invocation, so it
// is a leaf: the standard library and golang.org/x/sys only. The session DB
// stays the source of truth for history; this file caches what only the live
// agent process can tell captain (its PID, messaging socket and token, cmux
// surface) and what a launcher or host wants to keep with it.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SchemaVersion is the version stamped on every state file this package writes.
const SchemaVersion = 1

// State is one session's file. Each section has a single writer: the hook owns
// Process, Messaging, Codex, Surface, Turns and Waiter; the statusline owns
// Stats; launchers own PromptSpec and share Lineage with the hook; the
// provider host that runs the agent owns Control; hosts write their own
// Metadata key.
type State struct {
	Version        int    `json:"version"`
	SessionID      string `json:"sessionId"`
	Provider       string `json:"provider,omitempty"`
	Title          string `json:"title,omitempty"`
	CWD            string `json:"cwd,omitempty"`
	TranscriptPath string `json:"transcriptPath,omitempty"`

	Process   *Process   `json:"process,omitempty"`
	Messaging *Messaging `json:"messaging,omitempty"`
	Control   *Control   `json:"control,omitempty"`
	Codex     *Codex     `json:"codex,omitempty"`
	Surface   *Surface   `json:"surface,omitempty"`
	Turns     *Turns     `json:"turns,omitempty"`
	Waiter    *Waiter    `json:"waiter,omitempty"`
	Stats     *Stats     `json:"stats,omitempty"`
	Lineage   *Lineage   `json:"lineage,omitempty"`

	// PromptSpec is the launcher's prompt reference and resolved run options,
	// kept so the session can be re-run or resumed as it was started.
	PromptSpec json.RawMessage `json:"promptSpec,omitempty"`
	// Metadata is namespaced by owner (e.g. "gavel") and opaque to captain.
	Metadata map[string]json.RawMessage `json:"metadata,omitempty"`

	StartedAt time.Time  `json:"startedAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// Process is the agent process; StartedAt guards against PID reuse (see Live).
type Process struct {
	PID       int       `json:"pid"`
	PPID      int       `json:"ppid,omitempty"`
	StartedAt time.Time `json:"startedAt"`
}

// Messaging is Claude Code's messaging socket. The token authenticates to the
// agent's input, which is why the file is 0600 in a 0700 directory.
type Messaging struct {
	Socket string `json:"socket"`
	Token  string `json:"token"`
}

// Control is the socket captain's own provider host serves for an agent it
// runs (pkg/session/control): it takes messages for the live turn, interrupts,
// and answers to the approvals and questions the agent is waiting on. Process
// is the host serving it, not the agent; the socket is 0600 in this 0700
// directory, so only the user reaches it.
type Control struct {
	Socket  string  `json:"socket"`
	Process Process `json:"process"`
}

// Live reports whether the host that recorded the socket is still running.
func (c *Control) Live() bool { return c != nil && c.Socket != "" && Live(c.Process) }

type Codex struct {
	Home     string `json:"home,omitempty"`
	ThreadID string `json:"threadId,omitempty"`
}

// Surface is the cmux pane the agent runs in. Ref, Title and Workspace come
// from cmux's tree; the rest from the CMUX_* environment cmux gives the pane.
type Surface struct {
	SurfaceID   string `json:"surfaceId,omitempty"`
	SurfaceRef  string `json:"surfaceRef,omitempty"`
	WorkspaceID string `json:"workspaceId,omitempty"`
	TabID       string `json:"tabId,omitempty"`
	PanelID     string `json:"panelId,omitempty"`
	Port        int    `json:"port,omitempty"`
	AgentKind   string `json:"agentKind,omitempty"`
	SocketPath  string `json:"socketPath,omitempty"`
	ClaudePID   int    `json:"claudePid,omitempty"`
	Title       string `json:"title,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
}

// SurfaceFromEnvironment reads the cmux pane from a process environment, or nil
// when the process is not in a cmux pane.
func SurfaceFromEnvironment(environment map[string]string) *Surface {
	surface := Surface{
		SurfaceID: environment["CMUX_SURFACE_ID"], WorkspaceID: environment["CMUX_WORKSPACE_ID"],
		TabID: environment["CMUX_TAB_ID"], PanelID: environment["CMUX_PANEL_ID"],
		AgentKind: environment["CMUX_AGENT_LAUNCH_KIND"], SocketPath: environment["CMUX_SOCKET_PATH"],
	}
	surface.Port, _ = strconv.Atoi(environment["CMUX_PORT"])
	surface.ClaudePID, _ = strconv.Atoi(environment["CMUX_CLAUDE_PID"])
	if surface == (Surface{}) {
		return nil
	}
	return &surface
}

type Turns struct {
	Count      int       `json:"count"`
	LastEvent  string    `json:"lastEvent,omitempty"`
	LastTurnAt time.Time `json:"lastTurnAt,omitzero"`
}

// Waiter is the armed asyncRewake hook that wakes an idle agent when a message
// arrives; while it is armed, a queued message reaches the agent without a push.
type Waiter struct {
	PID       int       `json:"pid"`
	ArmedAt   time.Time `json:"armedAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Stats struct {
	CostUSD float64   `json:"costUsd,omitempty"`
	Tokens  int64     `json:"tokens,omitempty"`
	At      time.Time `json:"at"`
}

type Lineage struct {
	ParentSessionID    string   `json:"parentSessionId,omitempty"`
	RootSessionID      string   `json:"rootSessionId,omitempty"`
	PreviousSessionIDs []string `json:"previousSessionIds,omitempty"`
	Subagents          []string `json:"subagents,omitempty"`
}

// Store is a directory of session state files and inboxes.
type Store struct {
	Dir string
}

// DefaultDir is $XDG_CACHE_HOME/captain/session, else the OS user cache
// directory's captain/session.
func DefaultDir() (string, error) {
	root := os.Getenv("XDG_CACHE_HOME")
	if root == "" {
		var err error
		root, err = os.UserCacheDir()
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("session cache directory must be absolute, got %q", root)
	}
	return filepath.Join(root, "captain", "session"), nil
}

// Load reads a session's state. A session with no file yet wraps os.ErrNotExist.
func (s Store) Load(sessionID string) (State, error) {
	path, err := s.statePath(sessionID)
	if err != nil {
		return State{}, err
	}
	return readState(path)
}

// Update applies fn to the session's state under an exclusive lock shared with
// every other process using the same directory, and writes the result
// atomically. Nothing is written when fn fails.
func (s Store) Update(sessionID string, fn func(*State) error) (State, error) {
	path, err := s.statePath(sessionID)
	if err != nil {
		return State{}, err
	}
	unlock, err := s.lock(sessionID)
	if err != nil {
		return State{}, err
	}
	defer unlock()

	current, err := readState(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return State{}, err
	}
	if err := fn(&current); err != nil {
		return State{}, err
	}
	now := time.Now()
	current.Version = SchemaVersion
	current.SessionID = sessionID
	if current.StartedAt.IsZero() {
		current.StartedAt = now
	}
	current.UpdatedAt = now
	if err := writeJSONAtomic(path, current); err != nil {
		return State{}, err
	}
	return current, nil
}

// UpdateExisting is Update for a session whose state file exists, reporting
// false without writing when none does: for writers that add to what
// captain-hook recorded and must not create a file for a session without it.
func (s Store) UpdateExisting(sessionID string, fn func(*State) error) (State, bool, error) {
	path, err := s.statePath(sessionID)
	if err != nil {
		return State{}, false, err
	}
	// Check before taking the lock: locking creates {id}.lock, which must not
	// appear for a session captain-hook never recorded.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return State{}, false, nil
	} else if err != nil {
		return State{}, false, fmt.Errorf("stat %s: %w", path, err)
	}
	exists := true
	saved, err := s.Update(sessionID, func(current *State) error {
		if current.Version == 0 {
			exists = false
			return errSkipUpdate
		}
		return fn(current)
	})
	if errors.Is(err, errSkipUpdate) {
		return State{}, false, nil
	}
	return saved, exists, err
}

var errSkipUpdate = errors.New("session has no state file")

// Path is where sessionID's state file lives.
func (s Store) Path(sessionID string) (string, error) { return s.statePath(sessionID) }

func (s Store) statePath(sessionID string) (string, error) {
	if err := validName("session id", sessionID); err != nil {
		return "", err
	}
	if s.Dir == "" {
		return "", errors.New("session state store has no directory")
	}
	return filepath.Join(s.Dir, sessionID+".json"), nil
}

func (s Store) ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating session state directory %s: %w", dir, err)
	}
	return nil
}

// lock takes the per-session flock that orders every writer of the state file
// and inbox transitions that must not interleave.
func (s Store) lock(sessionID string) (func(), error) {
	if err := s.ensureDir(s.Dir); err != nil {
		return nil, err
	}
	path := filepath.Join(s.Dir, sessionID+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening session lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("locking session %s: %w", sessionID, err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

func readState(path string) (State, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return State{}, fmt.Errorf("reading session state: %w", err)
	}
	var state State
	if err := json.Unmarshal(data, &state); err != nil {
		return State{}, fmt.Errorf("parsing session state %s: %w", path, err)
	}
	return state, nil
}

// writeJSONAtomic writes v next to path and renames it into place, so a reader
// never sees a partial file.
func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file for %s: %w", path, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing %s: %w", tmp.Name(), err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("setting mode on %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("replacing %s: %w", path, err)
	}
	return nil
}

// validName refuses anything that is not one plain path element, so an id can
// never address a file outside the store.
func validName(kind, name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return fmt.Errorf("invalid %s %q", kind, name)
	}
	return nil
}
