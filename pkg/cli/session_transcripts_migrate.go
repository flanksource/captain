package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/flanksource/commons/logger"
)

type SessionTranscriptMigrateOptions struct {
	BatchSize int  `flag:"batch-size" help:"Sessions to read per batch" default:"200"`
	Truncate  bool `flag:"truncate" help:"Truncate captain_messages once every session is moved, freeing its disk space"`
}

type SessionTranscriptMigrateResult struct {
	Sessions  int    `json:"sessions"`
	Truncated bool   `json:"truncated"`
	Garbage   int    `json:"garbageSwept"`
	Store     string `json:"store"`
}

// RunSessionTranscriptMigrate moves every session's messages from the legacy
// captain_messages table into the transcript store. It is resumable: each
// session moves in its own transaction, and a moved session leaves no row
// behind, so a re-run continues where an interrupted one stopped.
func RunSessionTranscriptMigrate(ctx context.Context, opts SessionTranscriptMigrateOptions) (any, error) {
	// Migrating: on a database only a previous release has migrated, the
	// transcript pointer table does not exist yet.
	db, err := captainServeDB(ctx)
	if err != nil {
		return nil, err
	}
	batch := opts.BatchSize
	if batch <= 0 {
		batch = 200
	}
	result := SessionTranscriptMigrateResult{}
	for {
		ids, err := db.ListLegacyTranscriptSessions(ctx, batch)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if _, err := db.MoveLegacyTranscript(ctx, id); err != nil {
				return result, fmt.Errorf("move transcript of session %s: %w", id, err)
			}
			result.Sessions++
		}
		logger.Infof("moved %d session transcript(s) to the transcript store", result.Sessions)
	}
	if opts.Truncate {
		if err := db.TruncateLegacyMessages(ctx); err != nil {
			return result, err
		}
		result.Truncated = true
	}
	if result.Garbage, err = db.SweepTranscriptGarbage(ctx, time.Hour); err != nil {
		return result, err
	}
	pointer, err := db.TranscriptStoreURL(ctx)
	if err != nil {
		return result, err
	}
	result.Store = pointer
	return result, nil
}
