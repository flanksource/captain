package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"net/http"
	"os"
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/load"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	clickycache "github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/registry"
	"github.com/flanksource/clicky/route"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	clickyvalkey "github.com/flanksource/clicky/valkey"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
	"github.com/valkey-io/valkey-go"
)

// sessionCacheURLEnv names the Valkey/Redis server the session cache writes
// its L2 to. Unset, the cache lives in the serve process only.
const sessionCacheURLEnv = "CAPTAIN_SESSION_CACHE_URL"

type sessionCacheContextKey struct{}
type hostSessionCacheContextKey struct{}

// WithSessionCache carries the serve session cache on a request's context.
// The clicky RPC executor runs a command in the HTTP request's context, so
// the RPC-executed session commands see it too; a CLI process never has it.
func WithSessionCache(ctx context.Context, cache *sessioncache.Service) context.Context {
	return context.WithValue(ctx, sessionCacheContextKey{}, cache)
}

// SessionCacheMiddleware puts cache on every request's context. A host that
// embeds Captain's session handlers (SessionHandler, SessionReader) mounts it
// around them so their reads go through the cache.
func SessionCacheMiddleware(cache *sessioncache.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), hostSessionCacheContextKey{}, cache)
			if cache != nil {
				ctx = sessionquery.WithTranscriptNamespace(ctx, cache.Namespace())
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func monitoredSessionCacheMiddleware(cache *sessioncache.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(WithSessionCache(r.Context(), cache)))
		})
	}
}

// SessionCacheFromContext is the session cache a read in ctx may use: the one
// the request carries, and only when ctx reads the monitored database, the one
// it caches. It is nil otherwise (a CLI process, a handler mounted without
// SessionCacheMiddleware, another database context): read the database then.
func SessionCacheFromContext(ctx context.Context) *sessioncache.Service {
	if cache, _ := ctx.Value(hostSessionCacheContextKey{}).(*sessioncache.Service); cache != nil {
		return cache
	}
	if activeDatabaseContextName(ctx) != defaultDatabaseContextName {
		return nil
	}
	cache, _ := ctx.Value(sessionCacheContextKey{}).(*sessioncache.Service)
	return cache
}

// NewSessionCache builds a session cache over db, the monitored database, with
// an L2 at CAPTAIN_SESSION_CACHE_URL when it is set. It reads nothing until
// RunSessionCache starts it or a request reads through it.
type SessionCacheOptions struct {
	Namespace string
	Store     clickycache.ChangeStore
	Scoped    bool
	RowFilter *database.SessionListFilter
}

func NewSessionCache(ctx context.Context, db *database.DB, options ...SessionCacheOptions) (*sessioncache.Service, error) {
	if len(options) > 1 {
		return nil, errors.New("session cache accepts at most one options value")
	}
	var opts SessionCacheOptions
	if len(options) == 1 {
		opts = options[0]
	}
	if opts.Store == nil {
		store, err := sessionCacheStore()
		if err != nil {
			return nil, err
		}
		opts.Store = store
	}
	return sessioncache.New(ctx, sessioncache.Options{
		DB: db, Store: opts.Store, Namespace: opts.Namespace, Scoped: opts.Scoped, RowFilter: opts.RowFilter, ComposeView: composeSessionViewByID(db),
		OnError: func(err error) { logger.Warnf("session cache: %v", err) },
		OnWarm: func(rows int, took time.Duration) {
			logger.Infof("session cache: warmed %d session rows from the last %s in %s", rows, sessioncache.DefaultWindow, took.Round(time.Millisecond))
		},
	})
}

// RunSessionCache keeps cache warm and current until ctx ends. The returned
// func stops it and drains its pending L2 writes.
func RunSessionCache(ctx context.Context, cache *sessioncache.Service) func() {
	followCtx, stopFollow := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		followSessionCache(followCtx, cache)
	}()
	return func() {
		stopFollow()
		<-done
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := cache.Close(closeCtx); err != nil {
			logger.Warnf("session cache: drain: %v", err)
		}
	}
}

// followSessionCache keeps following changes, restarting after a failure;
// while it is not following, list reads go to the database.
func followSessionCache(ctx context.Context, cache *sessioncache.Service) {
	for ctx.Err() == nil {
		started := time.Now()
		err := cache.Follow(ctx)
		if ctx.Err() != nil {
			return
		}
		logger.Errorf("session cache: %v; list reads use the database until it resumes", err)
		if time.Since(started) < time.Minute {
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		}
	}
}

func sessionCacheStore() (clickycache.ChangeStore, error) {
	url := os.Getenv(sessionCacheURLEnv)
	if url == "" {
		logger.Infof("session cache: L1 only (set %s for a shared L2)", sessionCacheURLEnv)
		return nil, nil
	}
	options, err := valkey.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sessionCacheURLEnv, err)
	}
	options.Dialer.Timeout = time.Second
	client, err := valkey.NewClient(options)
	if err != nil {
		return nil, fmt.Errorf("%s: connect: %w", sessionCacheURLEnv, err)
	}
	store, ok := clickyvalkey.NewStore(client).(clickycache.ChangeStore)
	if !ok {
		return nil, errors.New("valkey store does not implement the change store the session cache needs")
	}
	logger.Infof("session cache: L2 at %s", database.MaskDSN(url))
	return store, nil
}

// sessionView is a session's cacheable projection: through the serve cache
// when this read may use it, else composed now.
func sessionView(ctx context.Context, db sessionGetStore, folded sessionquery.FoldedOverview, metadataOnly bool) (sessioncache.View, error) {
	if cache := SessionCacheFromContext(ctx); cache != nil && metadataOnly {
		stop := rpchttp.Track(ctx, "cache")
		defer stop()
		return cache.View(ctx, folded.Session.ID)
	}
	return composeSessionView(ctx, db, folded, metadataOnly)
}

func composeSessionView(ctx context.Context, db sessionGetStore, folded sessionquery.FoldedOverview, metadataOnly bool) (sessioncache.View, error) {
	detail, provenance, err := composeSessionDetail(ctx, db, folded.Session, folded.Transcript, metadataOnly)
	if err != nil {
		return sessioncache.View{}, err
	}
	if metadataOnly {
		detail.Messages = nil
		detail.Events = nil
	}
	return sessioncache.View{ID: folded.Session.ID.String(), Detail: detail, Facets: provenance.Facets()}, nil
}

// composeSessionViewByID is the cache's view source: the session is resolved
// again, so a background refresh composes what the database holds now.
func composeSessionViewByID(db *database.DB) func(context.Context, uuid.UUID) (sessioncache.View, error) {
	return func(ctx context.Context, id uuid.UUID) (sessioncache.View, error) {
		sessions, err := sessionquery.ResolveFolded(ctx, db, id.String())
		if errors.Is(err, database.ErrSessionNotFound) {
			return sessioncache.View{}, sessioncache.ErrNotFound
		}
		if err != nil {
			return sessioncache.View{}, err
		}
		for _, folded := range sessions {
			if folded.Session.ID == id {
				return composeSessionView(ctx, db, folded, true)
			}
		}
		return sessioncache.View{}, sessioncache.ErrNotFound
	}
}

func facetSupplied(facets map[string]string, facet load.Facet) bool {
	source, ok := facets[string(facet)]
	return ok && source != string(load.SourceNone)
}

// registerSessionCacheRoutes exposes the session cache under prefix:
// session-rows (the cached list rows, one by session id at
// <prefix>/session-rows/<id>) and session-views (the cached views, without
// their transcripts), each with its changelog as SSE at <prefix>/<name>/changes
// for clients to invalidate what they show. Only serve mounts them, so they go
// on a registry of their own rather than registry.Default.
func registerSessionCacheRoutes(router *route.Router, prefix string) error {
	var resources registry.Registry
	if err := registry.NewResource[SessionRecord]("session-picker").
		Rows(func(ctx context.Context, _ registry.Request) (iter.Seq2[SessionRecord, error], error) {
			cache := SessionCacheFromContext(ctx)
			return func(yield func(SessionRecord, error) bool) {
				if cache == nil || !cache.Warmed() {
					return
				}
				rows, err := cache.ResidentRows(ctx)
				if err != nil {
					yield(SessionRecord{}, err)
					return
				}
				for _, row := range rows {
					if !yield(projectSession(sessionRecordFromCacheRow(row), "picker"), nil) {
						return
					}
				}
			}, nil
		}).
		RegisterIn(&resources); err != nil {
		return err
	}
	if err := registry.NewResource[SessionRecord]("session-rows").
		Rows(func(ctx context.Context, _ registry.Request) (iter.Seq2[SessionRecord, error], error) {
			cache, err := requireSessionCache(ctx)
			if err != nil {
				return nil, err
			}
			rows, ok, err := cache.Rows(ctx, func(database.SessionCacheRow) bool { return true })
			if err != nil || !ok {
				return nil, errors.Join(err, cacheColdError(ok))
			}
			return func(yield func(SessionRecord, error) bool) {
				for _, row := range rows {
					if !yield(sessionRecordFromCacheRow(row), nil) {
						return
					}
				}
			}, nil
		}).
		Lookup(lookupSessionCacheRow).
		Changes(func(ctx context.Context) (clickycache.ChangeFeed, error) {
			cache, err := requireSessionCache(ctx)
			if err != nil {
				return clickycache.ChangeFeed{}, err
			}
			return cache.RowChanges(), nil
		}).
		RegisterIn(&resources); err != nil {
		return err
	}
	if err := registry.NewResource[sessioncache.ViewEntry]("session-views").
		Rows(func(ctx context.Context, _ registry.Request) (iter.Seq2[sessioncache.ViewEntry, error], error) {
			cache, err := requireSessionCache(ctx)
			if err != nil {
				return nil, err
			}
			entries, err := cache.Views(ctx)
			if err != nil {
				return nil, err
			}
			return func(yield func(sessioncache.ViewEntry, error) bool) {
				for _, entry := range entries {
					if !yield(entry, nil) {
						return
					}
				}
			}, nil
		}).
		Changes(func(ctx context.Context) (clickycache.ChangeFeed, error) {
			cache, err := requireSessionCache(ctx)
			if err != nil {
				return clickycache.ChangeFeed{}, err
			}
			return cache.ViewChanges(), nil
		}).
		RegisterIn(&resources); err != nil {
		return err
	}
	resources.RegisterRoutes(router, prefix)
	return nil
}

func lookupSessionCacheRow(ctx context.Context, id string) (SessionRecord, error) {
	cache, err := requireSessionCache(ctx)
	if err != nil {
		return SessionRecord{}, err
	}
	sessionID, err := uuid.Parse(id)
	if err != nil {
		return SessionRecord{}, fmt.Errorf("session id %q: %w", id, fs.ErrNotExist)
	}
	row, err := cache.Row(ctx, sessionID)
	if errors.Is(err, sessioncache.ErrNotFound) {
		return SessionRecord{}, fmt.Errorf("session %s: %w", id, fs.ErrNotExist)
	}
	if err != nil {
		return SessionRecord{}, err
	}
	return sessionRecordFromCacheRow(row), nil
}

func sessionRecordFromCacheRow(row database.SessionCacheRow) SessionRecord {
	return recordFromOverview(overviewFromSummary(row.SessionListSummary))
}

// requireSessionCache is the cache a cache route reads, or fs.ErrNotExist
// (HTTP 404) when this request's database context has none.
func requireSessionCache(ctx context.Context) (*sessioncache.Service, error) {
	if cache := SessionCacheFromContext(ctx); cache != nil {
		return cache, nil
	}
	return nil, fmt.Errorf("no session cache for database context %q: %w", activeDatabaseContextName(ctx), fs.ErrNotExist)
}

func cacheColdError(ok bool) error {
	if ok {
		return nil
	}
	return errors.New("session cache is not warm yet")
}
func handleSessionChanges(w http.ResponseWriter, r *http.Request) {
	registry.StreamChanges(w, r, func(ctx context.Context) (clickycache.ChangeFeed, error) {
		service, err := requireSessionCache(ctx)
		if err != nil {
			return clickycache.ChangeFeed{}, err
		}
		return service.Changes(), nil
	})
}
