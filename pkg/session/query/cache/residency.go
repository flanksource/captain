package cache

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/clicky/cache/collection"
	"github.com/google/uuid"
)

// Map activity age onto Clicky's one-hour ranking window. Live sessions
// and explicit touches outrank idle rows even when the latter have longer TTLs.
func rowReference(row database.SessionCacheRow) time.Time {
	now := time.Now()
	if row.Live {
		return now
	}
	age := max(time.Duration(0), now.Sub(row.Activity))
	status := database.SessionLifecycleStatus(row.LifecycleStatus)
	if status.Terminal() && status != database.SessionLifecycleFailed && status != database.SessionLifecyclePartial {
		return now.Add(-age / 6)
	}
	return now.Add(-age / 24)
}

// Touch promotes the canonical list row. A child may be outside the host's
// list population even when the caller has permission to read its detail.
func (s *Service) Touch(ctx context.Context, id uuid.UUID) error {
	if s.scoped || !s.Warmed() {
		return nil
	}
	err := s.rows.Touch(ctx, collection.Key{ID: id.String()})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (v View) RefreshAfter(state collection.RefreshContext) time.Duration {
	if v.Detail == nil || database.SessionLifecycleStatus(v.Detail.LifecycleStatus).Terminal() {
		return 0
	}
	switch age := state.Now.Sub(state.LastAccessedAt); {
	case age >= time.Hour:
		return 20 * v.FreshFor
	case age >= 5*time.Minute:
		return 5 * v.FreshFor
	default:
		return v.FreshFor
	}
}

// ResidentRows deliberately accepts partial L0 coverage. History searches
// use the full list path, where a partial page would be incorrect.
func (s *Service) ResidentRows(ctx context.Context) ([]database.SessionCacheRow, error) {
	page, err := s.rows.Query(ctx, collection.Query[database.SessionCacheRow]{})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(page.Items, CompareListOrder)
	return page.Items, nil
}
