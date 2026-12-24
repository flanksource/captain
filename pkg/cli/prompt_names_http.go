package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/clicky/cache/swr"
)

func executedPrompts(ctx context.Context, query string) ([]PromptSummary, error) {
	db, err := captainDB(ctx)
	if err != nil {
		return nil, err
	}
	cache := SessionCacheFromContext(ctx)
	opts := snapshots.Pages
	var generation uint64
	if cache != nil {
		generation = cache.Generation()
	} else {
		opts.Force = true
	}
	key := fmt.Sprintf("executed/%p/%s/%d", db, activeDatabaseContextName(ctx), generation)
	names, err := swr.LoadLocal(ctx, snapshots.Pool, opts, key, func(ctx context.Context) ([]database.NamedPrompt, error) {
		return db.ListNamedPrompts(ctx)
	})
	if err != nil {
		return nil, err
	}
	out := make([]PromptSummary, 0, len(names))
	query = strings.ToLower(strings.TrimSpace(query))
	for _, name := range names {
		if strings.Contains(strings.ToLower(name.Name), query) {
			out = append(out, PromptSummary{ID: "executed:" + name.Name, Name: name.Name, Source: "executed", SourceID: "executed", SourceKind: "executed", Origin: name.Origin, RunID: name.RunID.String(), SessionID: name.SessionID.String(), QueuedAt: name.QueuedAt.Format(time.RFC3339Nano)})
		}
	}
	return out, nil
}
