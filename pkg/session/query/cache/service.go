// Package cache keeps Captain's session list rows and session inspector views
// in a clicky object cache: an in-process L1 with an optional shared L2 written
// back asynchronously. Reads go through it (L1, then L2, then the database);
// a long-running host warms the recent list rows, and PostgreSQL change
// notifications refresh what it holds.
package cache

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	clickycache "github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/collection"
	"github.com/flanksource/clicky/cache/memory"
	"github.com/google/uuid"
)

const (
	// DefaultWindow is how far back a long-running host warms list rows.
	DefaultWindow    = 7 * 24 * time.Hour
	defaultNamespace = "captain:sessions:v3"
	defaultViewFresh = 30 * time.Second

	warmPageSize      = 500
	rowsTTL           = DefaultWindow + 24*time.Hour
	viewsTTL          = 24 * time.Hour
	writeBackInterval = 200 * time.Millisecond
)

// ErrNotFound is what a ComposeView returns for a session that is gone.
var ErrNotFound = collection.ErrNotFound

// View is the cached render projection of one session: the composed session
// aggregate and the source of each of its facets. It holds no per-request
// state (hook state, live process, active chat, transcript window); readers
// lay that over a copy.
type View struct {
	ID       string            `json:"id"`
	FreshFor time.Duration     `json:"freshFor"`
	Detail   *session.Session  `json:"detail"`
	Facets   map[string]string `json:"facets"`
}

// Options configure a Service.
type Options struct {
	DB *database.DB
	// ComposeView builds a session's View from the database and its
	// transcript; it returns ErrNotFound for a session that is gone.
	ComposeView func(ctx context.Context, id uuid.UUID) (View, error)
	// Store is the shared L2; nil keeps the cache in this process.
	Store clickycache.ChangeStore
	// Namespace prefixes L2 keys. Default "captain:sessions:v1".
	Namespace string
	// Scoped serves only on-demand, authorized views without warming shared rows.
	Scoped bool
	// RowFilter selects the list population. The cache manages cursors and the activity window.
	// Defaults to root sessions. Use a distinct namespace for each population.
	RowFilter *database.SessionListFilter
	// Window is how far back Warm loads list rows. Default DefaultWindow.
	Window time.Duration
	// ViewRefreshAfter re-composes a view read this long after it was last
	// composed, in the background. Default 30s; negative disables it.
	ViewRefreshAfter time.Duration
	// OnError receives background failures (write-back, refreshes, listening).
	OnError func(error)
	// OnWarm, when set, hears each completed warm-up.
	OnWarm func(rows int, took time.Duration)
}

// Service is the session cache. Its zero value is not usable; build it with New.
type Service struct {
	db        *database.DB
	namespace string
	rowFilter database.SessionListFilter
	rows      *collection.Collection[database.SessionCacheRow]
	views     *collection.Collection[View]
	window    time.Duration
	onError   func(error)
	onWarm    func(int, time.Duration)
	scoped    bool

	windowStart atomic.Int64
	warmed      atomic.Bool
	generation  atomic.Uint64
	changes     clickycache.ChangeFeed
	viewed      *memory.Cache[uuid.UUID]
}

// New builds the cache. It reads nothing until it is used or warmed.
func New(ctx context.Context, opts Options) (*Service, error) {
	if opts.DB == nil || opts.ComposeView == nil || opts.OnError == nil {
		return nil, errors.New("session cache: a database, a view composer and an error handler are required")
	}
	if opts.Namespace == "" {
		opts.Namespace = defaultNamespace
	}
	if opts.Window <= 0 {
		opts.Window = DefaultWindow
	}
	switch {
	case opts.ViewRefreshAfter == 0:
		opts.ViewRefreshAfter = defaultViewFresh
	case opts.ViewRefreshAfter < 0:
		opts.ViewRefreshAfter = 0
	}
	viewMemory := memory.Options{MaxBytes: snapshots.Target / 5}
	viewed, err := memory.NewCache[uuid.UUID](memory.Options{MaxEntries: int(snapshots.Target / 4096)})
	if err != nil {
		return nil, fmt.Errorf("session cache viewed keys: %w", err)
	}
	s := &Service{db: opts.DB, namespace: opts.Namespace, window: opts.Window, scoped: opts.Scoped, viewed: viewed, onError: opts.OnError, onWarm: opts.OnWarm}
	store := opts.Store
	if store == nil {
		store = clickycache.NewMemory().(clickycache.ChangeStore)
	}
	s.changes = clickycache.ChangeFeed{Store: store, Key: opts.Namespace + ":invalidations"}
	s.rowFilter.RootsOnly = true
	if opts.RowFilter != nil {
		s.rowFilter = *opts.RowFilter
	}
	writeBack := &collection.WriteBack{FlushInterval: writeBackInterval}
	rows, err := collection.New(ctx, collection.Options[database.SessionCacheRow]{
		Namespace: opts.Namespace + ":rows:v2", ID: func(r database.SessionCacheRow) string { return r.ID.String() },
		Ref:        collection.Ref(rowReference),
		Prewarm:    collection.Prewarm{Since: time.Hour, Bytes: snapshots.Target / 10, ExplicitTouches: true},
		SourceMany: s.readRows,
		Memory:     memory.Options{MaxBytes: snapshots.Target / 10},
		Store:      opts.Store, TTL: rowsTTL, OnError: opts.OnError, WriteBack: writeBack, Source: s.readRow,
		Indexes: []collection.Index[database.SessionCacheRow]{{
			Name: "activity", Version: "1",
			Sort: func(r database.SessionCacheRow) float64 { return float64(r.Activity.UnixMicro()) },
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("session cache rows: %w", err)
	}
	views, err := collection.New(ctx, collection.Options[View]{
		Namespace: opts.Namespace + ":metadata:v5", ID: func(v View) string { return v.ID },
		Store: opts.Store, TTL: viewsTTL, OnError: opts.OnError, WriteBack: writeBack,
		Memory: viewMemory,
		Source: func(ctx context.Context, k collection.Key) (View, error) {
			id, err := uuid.Parse(k.ID)
			if err != nil {
				return View{}, fmt.Errorf("session cache: view key %q is not a session id: %w", k.ID, err)
			}
			view, err := opts.ComposeView(ctx, id)
			if err != nil {
				return View{}, err
			}
			if view.Detail == nil {
				return View{}, fmt.Errorf("session cache: view %s has no metadata", id)
			}
			metadata := *view.Detail
			if !s.scoped {
				row, found, err := s.rows.Lookup(ctx, k)
				if err != nil {
					return View{}, err
				}
				if found && row.Title != nil {
					metadata.Title = *row.Title
				}
			}
			metadata.Messages = nil
			metadata.Events = nil
			metadata.Turns = session.TurnSummaries(metadata.Turns)
			view.Detail = &metadata
			view.FreshFor = opts.ViewRefreshAfter
			return view, nil
		},
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("session cache views: %w", err), rows.Close(ctx))
	}
	s.rows, s.views = rows, views
	return s, nil
}

func (s *Service) readRows(ctx context.Context, scope string, ids []string) ([]database.SessionCacheRow, error) {
	rows := make([]database.SessionCacheRow, 0, len(ids))
	for _, id := range ids {
		row, err := s.readRow(ctx, collection.Key{Scope: scope, ID: id})
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *Service) readRow(ctx context.Context, k collection.Key) (database.SessionCacheRow, error) {
	id, err := uuid.Parse(k.ID)
	if err != nil {
		return database.SessionCacheRow{}, fmt.Errorf("session cache: row key %q is not a session id: %w", k.ID, err)
	}
	row, found, err := s.db.SessionCacheRowByID(ctx, id, s.rowFilter)
	if err != nil {
		return database.SessionCacheRow{}, err
	}
	if !found {
		return database.SessionCacheRow{}, collection.ErrNotFound
	}
	return row, nil
}

// Row returns the session's list row, reading it through from the database
// on a miss; ErrNotFound when there is no such session.
func (s *Service) Row(ctx context.Context, id uuid.UUID) (database.SessionCacheRow, error) {
	return s.rows.Get(ctx, collection.Key{ID: id.String()})
}

// View returns a private copy of the session's view, composing it on a miss.
func (s *Service) View(ctx context.Context, id uuid.UUID) (View, error) {
	view, err := s.views.Get(ctx, collection.Key{ID: id.String()})
	if err != nil {
		return View{}, err
	}
	if err := s.views.Touch(ctx, collection.Key{ID: id.String()}); err != nil {
		return View{}, err
	}
	if err := s.viewed.Set(ctx, id.String(), id, viewsTTL); err != nil {
		return View{}, err
	}
	return cloneView(view)
}

// cloneView deep-copies a view, because readers mutate the copy they lay
// per-request state over and L1 hands out the value it holds.
func cloneView(view View) (View, error) {
	raw, err := json.Marshal(view)
	if err != nil {
		return View{}, fmt.Errorf("session cache: copy view %s: %w", view.ID, err)
	}
	var out View
	if err := json.Unmarshal(raw, &out); err != nil {
		return View{}, fmt.Errorf("session cache: copy view %s: %w", view.ID, err)
	}
	return out, nil
}

// Warm loads every selected session row active within the window. Only a
// long-running host calls it; until it has, Rows reports the cache cold.
func (s *Service) Warm(ctx context.Context) (int, error) {
	if s.scoped {
		return 0, nil
	}
	s.warmed.Store(false)
	if err := s.rows.Prewarm(ctx, ""); err != nil {
		return 0, fmt.Errorf("prewarm session rows: %w", err)
	}
	start := time.Now().Add(-s.window)
	loaded, cursor := 0, ""
	for {
		filter := s.rowFilter
		filter.ActivityFrom, filter.Cursor, filter.Limit = &start, cursor, warmPageSize
		page, next, err := s.db.ListSessionCacheRows(ctx, filter)
		if err != nil {
			return loaded, err
		}
		if err := s.rows.Warm(ctx, func(yield func(database.SessionCacheRow, error) bool) {
			for _, row := range page {
				if !yield(row, nil) {
					return
				}
			}
		}); err != nil {
			return loaded, err
		}
		loaded += len(page)
		if next == "" {
			break
		}
		cursor = next
	}
	s.windowStart.Store(start.UnixNano())
	s.generation.Add(1)
	s.warmed.Store(true)
	return loaded, nil
}

// Generation partitions loaded query pages across observed changes.
func (s *Service) Generation() uint64 { return s.generation.Load() }

func (s *Service) Warmed() bool { return s.warmed.Load() }

// Namespace is the cache partition this service uses for the host's sessions.
func (s *Service) Namespace() string { return s.namespace }

// WindowStart is the oldest activity the warmed rows cover.
func (s *Service) WindowStart() time.Time { return time.Unix(0, s.windowStart.Load()) }

// Rows returns the cached rows active since WindowStart that match, newest
// first in the session list's order (activity, then id, descending). ok is
// false while the cache is cold.
func (s *Service) Rows(ctx context.Context, match func(database.SessionCacheRow) bool) (rows []database.SessionCacheRow, ok bool, err error) {
	if !s.Warmed() {
		return nil, false, nil
	}
	start := s.WindowStart()
	page, err := s.rows.Stored(ctx, collection.Query[database.SessionCacheRow]{
		Match: func(r database.SessionCacheRow) bool { return !r.Activity.Before(start) && match(r) },
	})
	if err != nil {
		return nil, false, err
	}
	rows = page.Items
	slices.SortFunc(rows, CompareListOrder)
	return rows, true, nil
}

// CompareListOrder orders rows as the session list does: activity, then id,
// both descending.
func CompareListOrder(a, b database.SessionCacheRow) int {
	if c := b.Activity.Compare(a.Activity); c != 0 {
		return c
	}
	return bytes.Compare(b.ID[:], a.ID[:])
}

// Refresh re-reads the given sessions: their list rows always, their views
// only where one was read, so a change does not compose sessions nobody opened.
func (s *Service) Refresh(ctx context.Context, ids ...uuid.UUID) error {

	var rowKeys, viewKeys []collection.Key
	previous := make(map[string]string, len(ids))
	for _, id := range ids {
		key := collection.Key{ID: id.String()}
		if !s.scoped {
			row, ok, err := s.rows.Lookup(ctx, key)
			if err != nil {
				return err
			}
			if ok && row.Title != nil {
				previous[key.ID] = *row.Title
			}
			rowKeys = append(rowKeys, key)
		}
		if _, err := s.viewed.Get(ctx, key.ID); err == nil {
			viewKeys = append(viewKeys, key)
		} else if !errors.Is(err, clickycache.ErrKeyNotFound) {
			return err
		}
	}
	var err error
	if len(rowKeys) > 0 {
		err = s.rows.Refresh(ctx, rowKeys...)
	}
	if len(viewKeys) > 0 {
		err = errors.Join(err, s.views.Refresh(ctx, viewKeys...))
	}
	s.generation.Add(1)
	if err != nil {
		return err
	}
	return s.publish(ctx, ids, previous)
}

func (s *Service) Changes() clickycache.ChangeFeed { return s.changes }

func (s *Service) publish(ctx context.Context, ids []uuid.UUID, previous map[string]string) error {
	for batch := range slices.Chunk(ids, 256) {
		events := make([]clickycache.Change, 0, len(batch))
		for _, id := range batch {
			event := clickycache.Change{Key: "/" + id.String(), Kind: clickycache.Updated, At: time.Now()}
			if !s.scoped {
				row, found, err := s.rows.Lookup(ctx, collection.Key{ID: id.String()})
				if err != nil {
					return err
				}
				if found && row.Title != nil && previous[id.String()] != *row.Title {
					data, err := json.Marshal(map[string]string{"title": *row.Title})
					if err != nil {
						return err
					}
					payload := json.RawMessage(data)
					event.Data = &payload
					if previous[id.String()] != "" {
						if err := s.Touch(ctx, id); err != nil {
							return err
						}
					}
				}
			}
			events = append(events, event)
		}
		if err := s.changes.Store.AppendChanges(ctx, clickycache.ChangeBatch{Key: s.changes.Key, Limit: 4096, Events: events}); err != nil {
			return err
		}
	}
	return nil
}

// Trim moves the window forward and drops the rows that fell out of it.
func (s *Service) Trim(ctx context.Context) error {
	if s.scoped {
		return nil
	}
	start := time.Now().Add(-s.window)
	s.windowStart.Store(start.UnixNano())
	page, err := s.rows.Stored(ctx, collection.Query[database.SessionCacheRow]{
		Match: func(r database.SessionCacheRow) bool {
			if r.Live || !r.Activity.Before(start) {
				return false
			}
			_, resident := s.rows.PeekL0(collection.Key{ID: r.ID.String()})
			return !resident
		},
	})
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range page.Items {
		errs = append(errs, s.rows.Delete(ctx, collection.Key{ID: row.ID.String()}))
	}
	return errors.Join(errs...)
}

// RowChanges and ViewChanges are the caches' changelogs, for SSE subscribers.
func (s *Service) RowChanges() clickycache.ChangeFeed  { return s.rows.Changes() }
func (s *Service) ViewChanges() clickycache.ChangeFeed { return s.views.Changes() }

// Close drains pending L2 writes and stops background work.
func (s *Service) Close(ctx context.Context) error {
	return errors.Join(s.views.Close(ctx), s.rows.Close(ctx))
}

func viewKeys(ids []uuid.UUID) []collection.Key {
	keys := make([]collection.Key, len(ids))
	for i, id := range ids {
		keys[i] = collection.Key{ID: id.String()}
	}
	return keys
}

// ViewEntry identifies one cached view without its transcript.
type ViewEntry struct {
	ID     string            `json:"id"`
	Facets map[string]string `json:"facets"`
}

// Views lists the views the cache holds.
func (s *Service) Views(ctx context.Context) ([]ViewEntry, error) {
	page, err := s.views.Query(ctx, collection.Query[View]{})
	if err != nil {
		return nil, err
	}
	entries := make([]ViewEntry, len(page.Items))
	for i, view := range page.Items {
		entries[i] = ViewEntry{ID: view.ID, Facets: view.Facets}
	}
	return entries, nil
}
