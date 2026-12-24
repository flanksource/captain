package monitor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexhome"
	"github.com/flanksource/captain/pkg/database"
	sessionprocess "github.com/flanksource/captain/pkg/session/process"
	"github.com/google/uuid"
)

// Process is one live claude/codex OS process observed via ps.
type Process struct {
	Source        string
	PID           int
	Status        string
	CPUPercent    float64
	MemoryPercent float64
	MemoryRSSKB   int64
	StartedAt     *time.Time
	CWD           string
	Command       string
	Environment   map[string]string
	home          string
	liveSessionID string
	evidence      string
	transcript    string
}

// pollProcesses is one monitor tick: sample agent processes, bind each to a
// session, persist the metrics snapshot, close vanished process rows, and feed
// the live transcript locations to the watcher (nil in one-shot runs).
func (m *Monitor) pollProcesses(ctx context.Context, watcher *transcriptWatcher) error {
	processes, err := m.cfg.DiscoverProcesses()
	if err != nil {
		return err
	}
	processes, err = m.identifyProcesses(processes)
	if err != nil {
		return err
	}
	sampledAt := time.Now().UTC()
	if len(processes) > 0 {
		m.noteActivity(sampledAt)
	}
	alive := make([]int64, 0, len(processes))
	paths, dirs := map[string]string{}, map[string]string{}
	var pollErr error
	for _, proc := range processes {
		alive = append(alive, int64(proc.PID))
		sessionID, err := m.resolveProcessSession(ctx, proc)
		if err != nil {
			pollErr = errors.Join(pollErr, fmt.Errorf("resolve session for pid %d: %w", proc.PID, err))
			continue
		}
		if err := m.persistProcess(ctx, sessionID, proc, sampledAt); err != nil {
			// The cached binding may name a session deleted since; resolve it
			// afresh next poll.
			m.sessionIDs.forgetSession(sessionID)
			m.samples.forgetSession(sessionID)
			pollErr = errors.Join(pollErr, fmt.Errorf("persist process pid %d: %w", proc.PID, err))
			continue
		}
		if watcher != nil {
			switch proc.Source {
			case "claude":
				if proc.CWD != "" {
					dirs[filepath.Join(proc.home, "projects", claude.NormalizePath(proc.CWD))] = proc.Source
				}
			case "codex":
				if proc.home != "" {
					dirs[filepath.Join(proc.home, "sessions", time.Now().Format("2006/01/02"))] = proc.Source
					break
				}
				for _, dir := range codexDayDirs(time.Now()) {
					dirs[dir] = proc.Source
				}
			}
			path := proc.transcript
			if path == "" {
				path, err = m.sessionTranscriptPath(ctx, sessionID)
			}
			if err != nil {
				pollErr = errors.Join(pollErr, err)
				continue
			}
			if path != "" {
				paths[path] = proc.Source
			}
		}
	}
	if pollErr != nil {
		return pollErr
	}
	m.samples.retainPIDs(alive)
	if m.samples.sweepDue(alive) {
		if _, err := m.db.EndVanishedProcesses(ctx, m.cfg.HostID, alive); err != nil {
			return err
		}
		m.samples.markSwept(alive)
	}
	if watcher != nil {
		return watcher.syncProcesses(paths, dirs)
	}
	return nil
}

// A running agent can switch sessions without changing its launch arguments,
// environment or PID. Its current identity supersedes any previous binding.
func (m *Monitor) resolveProcessSession(ctx context.Context, proc Process) (uuid.UUID, error) {
	providerSessionID := proc.liveSessionID
	if providerSessionID != "" {
		return m.providerSessionID(ctx, database.CreateSessionInput{
			ProviderSessionID: providerSessionID, Source: proc.Source, HostID: m.cfg.HostID, CWD: proc.CWD,
		})
	}
	key := processKey{pid: int64(proc.PID), startedAt: proc.StartedAt.UTC()}
	if prior, ok := m.samples.lastWritten(key); ok && prior.binding.provisional && prior.binding.source == proc.Source {
		return prior.binding.sessionID, nil
	}
	existing, err := m.db.FindProcessSessionID(ctx, m.cfg.HostID, bootID(), int64(proc.PID), *proc.StartedAt)
	if err != nil {
		return uuid.Nil, err
	}
	if existing != uuid.Nil {
		row, err := m.db.GetSession(ctx, existing)
		if err != nil {
			return uuid.Nil, err
		}
		if row.ProviderSessionID == "" && row.Path == "" && row.Source == proc.Source {
			return existing, nil
		}
	}
	session, err := m.db.CreateOrGetSession(ctx, database.CreateSessionInput{
		Source: proc.Source, HostID: m.cfg.HostID, CWD: proc.CWD,
		Description: "provisional session for live process",
	})
	if err != nil {
		return uuid.Nil, err
	}
	return session.ID, nil
}

// persistProcess writes a process sample only when it says something new: the
// binding changed, or the row's heartbeat is due. The heartbeat interval is the
// idle poll cadence, so a row is never staler than an idle monitor would leave
// it, and far inside staleProcessCutoff.
func (m *Monitor) persistProcess(ctx context.Context, sessionID uuid.UUID, proc Process, sampledAt time.Time) error {
	startedAt := proc.StartedAt.UTC()
	key := processKey{pid: int64(proc.PID), startedAt: startedAt}
	binding := processBinding{
		sessionID: sessionID, provisional: proc.liveSessionID == "", status: proc.Status, command: proc.Command, cwd: proc.CWD, source: proc.Source,
	}
	last, seen := m.samples.lastWritten(key)
	if seen && last.binding == binding && sampledAt.Sub(last.writtenAt) < m.cfg.IdleProcessInterval {
		return nil
	}
	input := database.SessionProcessInput{
		SessionID: sessionID, HostID: m.cfg.HostID, BootID: bootID(),
		PID: int64(proc.PID), ProcessStartedAt: startedAt,
		Status: proc.Status, Command: proc.Command, CWD: proc.CWD, Source: proc.Source,
		CPUPercent: proc.CPUPercent, MemoryPercent: proc.MemoryPercent, SampledAt: sampledAt,
	}
	if proc.MemoryRSSKB > 0 {
		rss := proc.MemoryRSSKB * 1024
		input.MemoryRSSBytes = &rss
	}
	if err := m.db.UpsertSessionProcess(ctx, input); err != nil {
		return err
	}
	if !seen || last.binding.sessionID != sessionID {
		log.Debugf("process %s pid=%d previous=%s session=%s evidence=%s", proc.Source, proc.PID, last.binding.sessionID, sessionID, proc.evidence)
	}
	m.samples.record(key, processSample{binding: binding, writtenAt: sampledAt})
	return nil
}

func (m *Monitor) sessionTranscriptPath(ctx context.Context, sessionID uuid.UUID) (string, error) {
	if path := m.samples.sessionPath(sessionID); path != "" {
		return path, nil
	}
	session, err := m.db.GetSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("read transcript path for session %s: %w", sessionID, err)
	}
	m.samples.rememberPath(sessionID, session.Path)
	return session.Path, nil
}

// codexDayDirs are codex's per-day rollout directories for now under every
// home it writes to: the user's and captain's isolated read-only home.
func codexDayDirs(now time.Time) []string {
	roots, err := codexhome.SessionRoots()
	if err != nil {
		log.Warnf("codex session roots: %v", err)
		return nil
	}
	dirs := make([]string, len(roots))
	for i, root := range roots {
		dirs[i] = filepath.Join(root, now.Format("2006/01/02"))
	}
	return dirs
}

func watchCodexDayDirs(watcher *transcriptWatcher, now time.Time) {
	for _, dir := range codexDayDirs(now) {
		watcher.watchDir(dir, "codex")
	}
}

// bootID is a stable-enough boot discriminator for the process identity key.
// PID + start time disambiguate across reboots in practice; a real boot id can
// replace this without a schema change.
func bootID() string { return "boot" }

func discoverAgentProcesses() ([]Process, error) {
	agents, err := sessionprocess.Discover(context.Background())
	if err != nil {
		return nil, err
	}
	processes := make([]Process, len(agents))
	for i, agent := range agents {
		processes[i] = Process{
			Source: agent.Source, PID: agent.PID, Status: agent.Status,
			CPUPercent: agent.CPUPercent, MemoryPercent: agent.MemoryPercent,
			MemoryRSSKB: int64(agent.RSSBytes / 1024), StartedAt: agent.StartedAt,
			CWD: agent.CWD, Command: agent.Command, Environment: agent.Environment,
		}
	}
	return processes, nil
}
