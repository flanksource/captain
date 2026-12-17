package cli

import (
	"context"

	clickyprocess "github.com/flanksource/clicky/process"
)

// withRunningProcesses corrects the sessions the database holds live against
// the processes running here now. The database knows what the monitor last
// sampled, and lists a launched session under its launcher's row only, so on
// its own it misses sessions that run and keeps ones that ended. A session
// with no process here (Codex's daemon, another host's) is left as recorded.
func withRunningProcesses(ctx context.Context, page sessionRecordPage, query sessionRecordQuery) (sessionRecordPage, error) {
	processes, err := discoverSessionProcesses()
	if err != nil {
		return sessionRecordPage{}, err
	}
	if err = enrichProcessesFromOS(processes); err != nil {
		return sessionRecordPage{}, err
	}
	snapshot, err := discoverProcesses(ctx, clickyprocess.SnapshotOptions{})
	if err != nil {
		return sessionRecordPage{}, err
	}
	byPID := make(map[int]agentProcess, len(processes))
	for _, process := range processes {
		byPID[process.PID] = process
	}
	records, listed := make([]SessionRecord, 0, len(page.Records)), map[string]bool{}
	for _, record := range page.Records {
		if local := record.Live != nil && record.Live.PID > 0 && (record.hostID == "" || record.hostID == captainHostID()); local {
			process, isAgent := byPID[record.Live.PID]
			if isAgent && process.SessionID != "" && process.SessionID != record.ID {
				continue
			}
			if _, running := snapshot.Get(record.Live.PID); !isAgent && !running {
				continue
			}
		}
		records, listed[record.ID] = append(records, record), true
	}
	for _, process := range filterAgentProcessesByProject(filterProcessesBySource(processes, query.Source), query.ProjectRoot) {
		if process.SessionID == "" || listed[process.SessionID] {
			continue
		}
		listed[process.SessionID] = true
		record := psRecord(ctx, process)
		// A launched session shares its provider id with its launcher's row.
		record.Source = process.Source
		if sessionMatchesQuery(record, query.Query) {
			records = append(records, record)
		}
	}
	page.Records, page.Total = records, len(records)
	return page, nil
}
