package monitor

import (
	"context"
	"os"
	"time"
)

// staleProcessCutoff is how long an open process row may go unobserved before
// the daily maintenance closes it. Live processes are re-sampled every poll,
// so only crash leftovers and rows from vanished monitors ever reach it.
const staleProcessCutoff = time.Hour

// sessionStateRetention is how long a dead session's captain-hook state file
// and inbox are kept after their last change, so a delivery status stays
// readable for a while after the agent exits.
const sessionStateRetention = 7 * 24 * time.Hour

// maintain is the daily database upkeep that rides the recon backfill: prune
// ingest bookkeeping for transcripts deleted from disk, close process rows no
// poll has observed recently, reap dead sessions' captain-hook state,
// and vacuum/analyze the embedded database.
func (m *Monitor) maintain(ctx context.Context) {
	sources, err := m.db.ListSessionSources(ctx)
	if err != nil {
		log.Warnf("maintenance: list transcript bookkeeping: %v", err)
		return
	}
	var missing []string
	for path := range sources {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			missing = append(missing, path)
		}
	}
	pruned, err := m.db.DeleteSessionSourcesByPaths(ctx, missing)
	if err != nil {
		log.Warnf("maintenance: prune transcript bookkeeping: %v", err)
	}
	closed, err := m.db.EndStaleSessionProcesses(ctx, time.Now().UTC().Add(-staleProcessCutoff))
	if err != nil {
		log.Warnf("maintenance: close stale processes: %v", err)
	}
	reapedState := 0
	if store, err := m.sessionState(); err != nil {
		log.Warnf("maintenance: session state: %v", err)
	} else if reaped, err := store.Reap(sessionStateRetention); err != nil {
		log.Warnf("maintenance: reap session state: %v", err)
	} else {
		reapedState = len(reaped)
	}
	if err := m.db.VacuumAnalyze(ctx); err != nil {
		log.Warnf("maintenance: vacuum analyze: %v", err)
	}
	log.Infof("daily maintenance: pruned %d orphaned transcript sources, closed %d stale processes, reaped %d dead session states", pruned, closed, reapedState)
}
