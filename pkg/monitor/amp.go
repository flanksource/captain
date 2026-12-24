package monitor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/amp"
)

const (
	// ampSyncInterval is how often Amp is asked which threads changed. Amp has
	// no local log to watch, and its list is the only change feed a personal
	// access token can read.
	ampSyncInterval = 30 * time.Second
	// ampSyncWindow bounds the first sync: older threads are not mirrored.
	ampSyncWindow = 30 * 24 * time.Hour
)

// syncAmpThreads mirrors the account's Amp threads into transcripts and
// ingests them, until ctx ends. Without an Amp token it does nothing.
func (m *Monitor) syncAmpThreads(ctx context.Context, ing *ingestor) {
	ticker := time.NewTicker(ampSyncInterval)
	defer ticker.Stop()
	for {
		if err := syncAmpOnce(ctx, ing); err != nil {
			log.Warnf("amp sync: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func syncAmpOnce(ctx context.Context, ing *ingestor) error {
	token, err := amp.ResolveToken()
	if err != nil || token.Token == "" {
		return err
	}
	client := amp.New(token.Token)
	threads, err := client.ListThreads(ctx, time.Now().Add(-ampSyncWindow), 0)
	if err != nil {
		return err
	}
	for _, thread := range threads {
		path, err := history.AmpTranscriptPath(thread.ID)
		if err != nil {
			return err
		}
		// The mirror's mtime is when the thread or its agent state last
		// changed, so an unchanged thread is not read again.
		changedAt := thread.UpdatedAt
		if thread.AgentState != nil && thread.AgentState.UpdatedAt.After(changedAt) {
			changedAt = thread.AgentState.UpdatedAt
		}
		if info, err := os.Stat(path); err == nil && !info.ModTime().Before(changedAt) {
			continue
		}
		messages, err := client.Messages(ctx, thread.ID)
		if err != nil {
			return err
		}
		data, err := amp.Transcript(thread, messages)
		if err != nil {
			return err
		}
		if len(data) == 0 {
			continue
		}
		if err := writeMirror(path, data, changedAt); err != nil {
			return err
		}
		if err := ing.ingestFile(ctx, api.TranscriptSourceAmp, path); err != nil {
			log.Warnf("ingest amp thread %s: %v", thread.ID, err)
			continue
		}
		if err := recordAmpState(ctx, ing, thread); err != nil {
			log.Warnf("record amp thread %s state: %v", thread.ID, err)
		}
	}
	return nil
}

// recordAmpState copies the thread's agent state onto its session. Amp threads
// have no local process, so this state is what marks one live.
func recordAmpState(ctx context.Context, ing *ingestor, thread amp.Thread) error {
	if thread.AgentState == nil {
		return nil
	}
	lifecycle, activity := database.SessionLifecycleRunning, database.SessionActivityWorking
	reason := ""
	switch thread.AgentState.State {
	case "working":
	case "awaiting_approval":
		activity = database.SessionActivityApproval
	case "idle":
		lifecycle, activity = database.SessionLifecycleSucceeded, database.SessionActivityIdle
	case "error":
		lifecycle, activity = database.SessionLifecycleFailed, database.SessionActivityIdle
		reason = "Amp reported an agent error"
	default:
		return nil
	}
	s, err := ing.db.GetSessionByIdentity(ctx, thread.ID, api.TranscriptSourceAmp, "", ing.monitor.cfg.HostID)
	if err != nil {
		return err
	}
	_, err = ing.db.UpdateSessionState(ctx, database.UpdateSessionStateInput{
		ID: s.ID, ExpectedVersion: s.StateVersion,
		LifecycleStatus: &lifecycle, ActivityState: &activity, StateReason: &reason,
	})
	return err
}

// writeMirror replaces path in one rename, so a reader never sees half a file.
func writeMirror(path string, data []byte, modified time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create amp transcript directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".amp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chtimes(tmp.Name(), modified, modified); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
