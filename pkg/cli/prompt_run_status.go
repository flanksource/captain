package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/runowner"
)

// PromptRunStatus is how a launched run stands: still running, or ended with
// Error, empty when it succeeded.
type PromptRunStatus struct {
	Running bool   `json:"running"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

// GetPromptRunStatus reads a run any captain process launched. A run whose
// process is gone is settled here, so it never reads as running.
// ErrUnknownPromptRun is a run neither this process nor the session store knows.
func GetPromptRunStatus(ctx context.Context, runID string) (PromptRunStatus, error) {
	if stream, ok := promptRuns.get(runID); ok {
		done, summary, message := stream.state()
		if !done {
			return PromptRunStatus{Running: true}, nil
		}
		if summary != nil {
			return PromptRunStatus{Success: summary.Success, Error: firstNonEmpty(summary.Error, message)}, nil
		}
		return PromptRunStatus{Error: message}, nil
	}
	db, err := captainDB(ctx)
	if err != nil {
		return PromptRunStatus{}, err
	}
	run, err := db.GetPromptRunByAdmissionKey(ctx, runID+resumeFallbackSuffix)
	if errors.Is(err, database.ErrPromptRunNotFound) {
		run, err = db.GetPromptRunByAdmissionKey(ctx, runID)
	}
	if errors.Is(err, database.ErrPromptRunNotFound) {
		return PromptRunStatus{}, fmt.Errorf("%w %q", ErrUnknownPromptRun, runID)
	}
	if err != nil {
		return PromptRunStatus{}, err
	}
	reclaimed, err := runowner.Reclaim(ctx, db, run.ID)
	if err != nil {
		return PromptRunStatus{}, err
	}
	if reclaimed != nil {
		run = reclaimed
	}
	switch run.State {
	case database.PromptRunStatePending, database.PromptRunStateRunning, database.PromptRunStateWaiting:
		return PromptRunStatus{Running: true}, nil
	case database.PromptRunStateSucceeded:
		return PromptRunStatus{Success: true}, nil
	default:
		return PromptRunStatus{Error: firstNonEmpty(run.Error, "run "+string(run.State))}, nil
	}
}
