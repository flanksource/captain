package monitor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexhome"
	"github.com/flanksource/captain/pkg/database"
)

const (
	// CodexEventTurnComplete is the only event codex's notify mechanism emits.
	CodexEventTurnComplete = "agent-turn-complete"
	// ClaudeEventStatusLine carries Claude Code's client-estimated session total.
	ClaudeEventStatusLine = "StatusLine"
)

// HookEvent is one normalized real-time signal: a Claude Code lifecycle or
// status-line event, or codex's notify agent-turn-complete. Events carry exact
// session identity and transcript location, replacing ps-based discovery for
// sessions that have hooks installed.
type HookEvent struct {
	Provider         string    `json:"provider,omitempty"` // claude | codex
	Event            string    `json:"event"`
	SessionID        string    `json:"sessionId,omitempty"` // provider session id / codex thread id
	TranscriptPath   string    `json:"transcriptPath,omitempty"`
	CWD              string    `json:"cwd,omitempty"`
	Detail           string    `json:"detail,omitempty"` // SessionStart source / SessionEnd reason
	ClaudeCLICostUSD *float64  `json:"claudeCliCostUsd,omitempty"`
	ReceivedAt       time.Time `json:"-"`
}

// NotifyHookEvent enqueues a hook event without blocking. Status-line refreshes
// use a separate queue so they cannot displace lifecycle events. Events are
// dropped when their queue is full or no locked run loop is draining it.
func (m *Monitor) NotifyHookEvent(ev HookEvent) {
	if ev.ReceivedAt.IsZero() {
		ev.ReceivedAt = time.Now().UTC()
	}
	events := m.hookEvents
	if ev.Event == ClaudeEventStatusLine {
		events = m.statusLineEvents
	}
	select {
	case events <- ev:
	default:
		log.Debugf("hook event queue full; dropping %s %s for %s", ev.Provider, ev.Event, ev.SessionID)
	}
}

// handleHookEvent maps one hook event onto monitor actions: SessionStart binds
// the session and arms tailing, activity events trigger a targeted ingest, and
// SessionEnd finalizes the transcript and closes the session's process rows.
func (m *Monitor) handleHookEvent(ctx context.Context, watcher *transcriptWatcher, ingestor *ingestor, ev HookEvent) {
	path := ev.TranscriptPath
	if ev.Provider == "codex" && path == "" {
		path = resolveCodexTranscript(ev.SessionID)
		if path == "" {
			// The rollout may not be flushed yet; arm today's day dir so the
			// eventual write is tailed, and let recon cover the rest.
			log.Debugf("hook codex/%s: no rollout found for thread %s yet", ev.Event, ev.SessionID)
			watchCodexDayDirs(watcher, time.Now())
			return
		}
	}
	if path != "" {
		// Hook events arrive over an unauthenticated localhost endpoint, so the
		// transcript path must be contained within the provider's session root
		// before any filesystem use. Clean and reject traversal inline so the
		// sanitized value is the one that flows to os.Stat.
		path = filepath.Clean(path)
		// Reject traversal as a standalone guard (recognized by CodeQL's
		// TaintedPath DotDotCheck) before enforcing root containment.
		if strings.Contains(path, "..") {
			log.Warnf("hook %s/%s: transcript %s contains path traversal", ev.Provider, ev.Event, path)
			return
		}
		if !withinHookRoot(ev.Provider, path) {
			log.Warnf("hook %s/%s: transcript %s is outside the %s session root", ev.Provider, ev.Event, path, ev.Provider)
			return
		}
	}
	if ev.Event == ClaudeEventStatusLine {
		m.recordClaudeStatusLineCost(ctx, ev, path)
		return
	}
	m.noteActivity(ev.ReceivedAt)

	switch ev.Event {
	case string(claude.HookEventSessionStart):
		if ev.SessionID != "" {
			if _, err := m.db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: ev.SessionID, Source: ev.Provider, HostID: m.cfg.HostID,
				CWD: ev.CWD, Path: path,
			}); err != nil {
				log.Warnf("hook %s/SessionStart: bind session %s: %v", ev.Provider, ev.SessionID, err)
			}
		}
		if path != "" {
			m.TrackTranscript(path, ev.Provider)
			watcher.track(path, ev.Provider)
		}
	case string(claude.HookEventSessionEnd):
		if path != "" {
			if err := ingestor.ingestFile(ctx, ev.Provider, path); err != nil {
				log.Warnf("hook %s/SessionEnd: ingest %s: %v", ev.Provider, path, err)
			}
			m.untrackTranscript(path)
		}
		m.endHookSessionProcesses(ctx, ev)
	default:
		// UserPromptSubmit / Stop / SubagentStop / agent-turn-complete: the
		// session made progress — tail it and ingest what is on disk now.
		// ingestFile is idempotent, so overlap with fsnotify-triggered ingest
		// of the same file is safe.
		if path != "" {
			m.TrackTranscript(path, ev.Provider)
			watcher.track(path, ev.Provider)
			if err := ingestor.ingestFile(ctx, ev.Provider, path); err != nil {
				log.Warnf("hook %s/%s: ingest %s: %v", ev.Provider, ev.Event, path, err)
			}
		}
	}
}

// recordClaudeStatusLineCost persists Claude Code's whole-session client
// estimate at session scope. The server derives the source and observation time
// rather than accepting either from the unauthenticated localhost payload.
func (m *Monitor) recordClaudeStatusLineCost(ctx context.Context, ev HookEvent, path string) {
	if ev.Provider != "claude" || ev.SessionID == "" || path == "" || ev.ClaudeCLICostUSD == nil {
		log.Warnf("hook %s/%s: session ID, transcript path, and CLI cost estimate are required", ev.Provider, ev.Event)
		return
	}
	sessionID, err := m.providerSessionID(ctx, database.CreateSessionInput{
		ProviderSessionID: ev.SessionID, Source: ev.Provider, HostID: m.cfg.HostID,
		CWD: ev.CWD, Path: path,
	})
	if err != nil {
		log.Warnf("hook claude/%s: bind session %s: %v", ev.Event, ev.SessionID, err)
		return
	}
	observedAt := ev.ReceivedAt.UTC()
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	}
	if err := m.db.ReportClaudeCLICost(ctx, sessionID, *ev.ClaudeCLICostUSD, observedAt); err != nil {
		m.sessionIDs.forgetSession(sessionID)
		log.Warnf("hook claude/%s: record session %s CLI cost estimate: %v", ev.Event, ev.SessionID, err)
	}
}

// endHookSessionProcesses closes the open process rows of the session named by
// a SessionEnd event. For reason=clear/resume the OS process lives on under a
// successor session id; the next process poll rebinds it.
func (m *Monitor) endHookSessionProcesses(ctx context.Context, ev HookEvent) {
	if ev.SessionID == "" {
		return
	}
	sessionID, err := m.providerSessionID(ctx, database.CreateSessionInput{
		ProviderSessionID: ev.SessionID, Source: ev.Provider, HostID: m.cfg.HostID, CWD: ev.CWD,
	})
	if err != nil {
		log.Warnf("hook %s/SessionEnd: resolve session %s: %v", ev.Provider, ev.SessionID, err)
		return
	}
	if _, err := m.db.EndSessionProcesses(ctx, sessionID); err != nil {
		log.Warnf("hook %s/SessionEnd: close processes for %s: %v", ev.Provider, ev.SessionID, err)
	}
	// The poll must rewrite a row closed under it if the process lives on.
	m.samples.forgetSession(sessionID)
}

// withinHookRoot reports whether cleanPath (already filepath.Clean'd) lives
// under the known session root for provider. Callers reject the path when this
// returns false so an untrusted hook can never point ingestion at an arbitrary
// file.
func withinHookRoot(provider, cleanPath string) bool {
	root, err := hookTranscriptRootOf(provider, cleanPath)
	return err == nil && root != ""
}

// hookTranscriptRoots are the session roots a provider writes transcripts
// under. Codex has two: the user's home and the isolated home captain starts
// read-only runs in.
func hookTranscriptRoots(provider string) ([]string, error) {
	switch provider {
	case "claude":
		return []string{claude.GetProjectsDir()}, nil
	case "codex":
		return codexhome.SessionRoots()
	case api.TranscriptSourceAPI:
		root, err := history.APITranscriptRoot()
		return []string{root}, err
	case api.TranscriptSourceAmp:
		root, err := history.AmpTranscriptRoot()
		return []string{root}, err
	default:
		return nil, fmt.Errorf("unknown hook provider %q", provider)
	}
}

// hookTranscriptRootOf is the provider root that contains path, or "" when
// none does.
func hookTranscriptRootOf(provider, path string) (string, error) {
	roots, err := hookTranscriptRoots(provider)
	if err != nil {
		return "", err
	}
	for _, root := range roots {
		if root != "" && strings.HasPrefix(path, root+string(filepath.Separator)) {
			return root, nil
		}
	}
	return "", nil
}

// resolveCodexTranscript finds the rollout file for a codex thread id. The
// notify payload carries no path, but rollout filenames end with the thread id
// (rollout-<timestamp>-<thread-id>.jsonl); check the recent day directories
// first, then fall back to the full sessions scan for long-running threads.
func resolveCodexTranscript(threadID string) string {
	if threadID == "" {
		return ""
	}
	suffix := "-" + threadID + ".jsonl"
	now := time.Now()
	for _, day := range []time.Time{now, now.AddDate(0, 0, -1)} {
		for _, dir := range codexDayDirs(day) {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), suffix) {
					return filepath.Join(dir, entry.Name())
				}
			}
		}
	}
	files, err := history.FindCodexSessionFiles()
	if err != nil {
		return ""
	}
	for _, file := range files {
		if strings.HasSuffix(filepath.Base(file), suffix) {
			return file
		}
	}
	return ""
}
