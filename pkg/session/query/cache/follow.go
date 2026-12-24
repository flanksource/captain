package cache

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/database"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	"github.com/flanksource/clicky/cache/memory"
	"github.com/google/uuid"
)

const (
	followDebounce = 250 * time.Millisecond
	trimInterval   = time.Hour
	followBuffer   = 1024
)

// Follow keeps the cache current until ctx ends: it LISTENs for session row
// and session content changes and refreshes the sessions they name, batched
// over a short debounce. Each time a LISTEN is (re-)established it warms the
// window again and refreshes the views it holds, so nothing changed while it
// was not listening is missed. When it stops, the cache is marked cold and
// list reads go to the database until the next Follow warms it.
func (s *Service) Follow(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer s.warmed.Store(false)
	changed := make(chan uuid.UUID, followBuffer)
	resync := make(chan struct{}, 1)
	failed := make(chan error, 2)
	notify := func(ids ...*uuid.UUID) {
		for _, id := range ids {
			if id != nil && *id != uuid.Nil {
				select {
				case changed <- *id:
				case <-ctx.Done():
				}
			}
		}
	}
	signalResync := func() {
		select {
		case resync <- struct{}{}:
		default:
		}
	}
	go func() {
		failed <- s.db.ListenRowChanges(ctx, database.RowChangeListener{
			OnChange: func(_ context.Context, change database.RowChange) error {
				id := change.ID
				if change.Table != database.RowChangeSessions {
					id = uuid.Nil
				}
				notify(&id, change.SessionID, change.RootSessionID)
				return nil
			},
			OnResync: func(context.Context) error { signalResync(); return nil },
		})
	}()
	go func() { failed <- s.listenSessionChanges(ctx, notify, signalResync) }()
	return s.applyChanges(ctx, changed, resync, failed)
}

func (s *Service) listenSessionChanges(ctx context.Context, notify func(...*uuid.UUID), resync func()) error {
	pool, err := s.db.Gorm().DB()
	if err != nil {
		return fmt.Errorf("session cache: database handle has no connection pool: %w", err)
	}
	conn, err := database.Listen(ctx, pool, sessionquery.SessionChangeChannel)
	if err != nil {
		return err
	}
	resync()
	return conn.Run(ctx, func(payload string) error {
		id, err := uuid.Parse(payload)
		if err != nil {
			return fmt.Errorf("session cache: %s payload %q is not a session id: %w", sessionquery.SessionChangeChannel, payload, err)
		}
		notify(&id)
		return nil
	}, func() error { resync(); return nil })
}

func (s *Service) applyChanges(ctx context.Context, changed <-chan uuid.UUID, resync <-chan struct{}, failed <-chan error) error {
	pending := map[uuid.UUID]struct{}{}
	debounce := time.NewTimer(time.Hour)
	debounce.Stop()
	trim := time.NewTicker(trimInterval)
	defer trim.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-failed:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("session cache stopped following changes: %w", err)
		case id := <-changed:
			if len(pending) == 0 {
				debounce.Reset(followDebounce)
			}
			pending[id] = struct{}{}
		case <-debounce.C:
			if err := s.refreshPending(ctx, pending); err != nil {
				return err
			}
			pending = map[uuid.UUID]struct{}{}
		case <-resync:
			if err := s.resync(ctx); err != nil {
				return err
			}
		case <-trim.C:
			if err := s.Trim(ctx); err != nil {
				s.onError(fmt.Errorf("session cache trim: %w", err))
			}
		}
	}
}

func (s *Service) refreshPending(ctx context.Context, pending map[uuid.UUID]struct{}) error {
	ids := make([]uuid.UUID, 0, len(pending))
	for id := range pending {
		ids = append(ids, id)
	}
	if err := s.Refresh(ctx, ids...); err != nil && ctx.Err() == nil {
		return fmt.Errorf("session cache refresh: %w", err)
	}
	return nil
}

// resync re-warms the window and refreshes every view held, after a LISTEN
// was (re-)established and could have missed notifications.
func (s *Service) resync(ctx context.Context) error {
	started := time.Now()
	rows, err := s.Warm(ctx)
	if err != nil {
		return fmt.Errorf("session cache warm: %w", err)
	}
	if s.onWarm != nil && !s.scoped {
		s.onWarm(rows, time.Since(started))
	}
	var viewed []uuid.UUID
	for id, err := range s.viewed.Rows(ctx, memory.RangeRequest{}) {
		if err != nil {
			return err
		}
		viewed = append(viewed, id)
	}
	if len(viewed) == 0 {
		return nil
	}
	if err := s.views.Refresh(ctx, viewKeys(viewed)...); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("session cache view resync: %w", err)
	}
	return s.publish(ctx, viewed, nil)
}
