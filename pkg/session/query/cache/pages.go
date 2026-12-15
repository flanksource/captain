package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/clicky/cache/swr"
)

type pageSnapshot struct {
	database.SessionListPage
	Activity []time.Time
}

// ListSessionSummaries loads pages beyond the resident window. Preserve
// activity separately because it is deliberately absent from the API JSON.
func (s *Service) ListSessionSummaries(ctx context.Context, filter database.SessionListFilter) (database.SessionListPage, error) {
	opts := snapshots.Pages
	if filter.LiveOnly {
		opts = snapshots.Live
	}
	key, err := json.Marshal(filter)
	if err != nil {
		return database.SessionListPage{}, err
	}
	id := fmt.Sprintf("page/%s/%p/%d/%s", s.namespace, s, s.Generation(), key)
	result, err := swr.LoadLocal(ctx, snapshots.Pool, opts, id, func(ctx context.Context) (pageSnapshot, error) {
		page, err := s.db.ListSessionSummaries(ctx, filter)
		if err != nil {
			return pageSnapshot{}, err
		}
		activity := make([]time.Time, len(page.Rows))
		for i, row := range page.Rows {
			activity[i] = row.ActivityAt
		}
		return pageSnapshot{SessionListPage: page, Activity: activity}, nil
	})
	if err != nil {
		return database.SessionListPage{}, err
	}
	for i := range result.Rows {
		result.Rows[i].ActivityAt = result.Activity[i]
	}
	return result.SessionListPage, nil
}
