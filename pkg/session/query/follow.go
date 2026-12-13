package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/load"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/google/uuid"
)

// FollowOptions controls a live session follow.
type FollowOptions struct {
	// Replay emits every message the session already holds before following.
	// Without it only messages that appear or change afterwards are emitted.
	Replay bool
	// Tail limits initial replay when no after cursor was supplied.
	Tail int
	// Cursor resumes the retained transcript changelog before considering After.
	Cursor string
	// After resumes a reader that already holds the transcript up to and
	// including this message id: the first emission skips it and every message
	// before it, so only what came later is replayed. A cursor naming one of
	// the session's prompt-run placeholders means the reader holds no
	// transcript message yet, so everything is replayed. Any other cursor no
	// message in the thread carries fails Follow with database.ErrInvalidSession.
	After string
}

// FollowState is the session's lifecycle position plus a fingerprint of the
// non-message facets the aggregate composes from the store. A consumer
// refetches the aggregate (plan, approvals, todos, files, costs) when Revision
// advances or Facets changes; Facets is opaque and only compared for equality.
type FollowState struct {
	Revision        int64  `json:"revision"`
	LifecycleStatus string `json:"lifecycleStatus"`
	ActivityState   string `json:"activityState"`
	Facets          string `json:"facets"`
}

// FollowEvent is exactly one of: a message upsert keyed by Message.ID, a state
// change, or a terminal error after which the stream closes.
type FollowEvent struct {
	Message *session.Message
	State   *FollowState
	Err     error
	Cursor  string
}

var terminalLifecycles = map[string]bool{
	string(database.SessionLifecycleSucceeded): true,
	"partial":                                    true,
	string(database.SessionLifecycleFailed):      true,
	string(database.SessionLifecycleCancelled):   true,
	string(database.SessionLifecycleInterrupted): true,
}

// Follow streams a session's unified messages and state as they change,
// driven by the captain_session_change notifications migration 83 emits.
//
// The identity resolves exactly as a session read does (ResolveFolded), and
// the whole thread is followed: the session, the transcript row it executed in
// and every session whose messages the thread lists. A shared materializer
// emits only messages whose content changed, so an enriched message
// is emitted again under the same id. Before the transcript reaches the
// database, messages come from the provider's log file instead.
//
// The channel closes when the session reaches a terminal lifecycle, when ctx
// is done, or after an error event. A LISTEN that cannot be established fails
// the call; there is no polling fallback.
func Follow(ctx context.Context, db *database.DB, id string, opts FollowOptions) (<-chan FollowEvent, error) {
	identity := strings.TrimSpace(id)
	if identity == "" {
		return nil, fmt.Errorf("%w: a session identity is required to follow", database.ErrInvalidSession)
	}
	if opts.Tail < 0 || opts.Tail > ordered.MaxPageSize {
		return nil, fmt.Errorf("%w: follow tail must be between 0 and %d", database.ErrInvalidSession, ordered.MaxPageSize)
	}
	hub, err := hubFor(db)
	if err != nil {
		return nil, err
	}
	f := &follower{db: db, identity: identity}
	thread, err := f.resolve(ctx)
	if err != nil {
		return nil, err
	}
	options := transcriptOptionsFromContext(ctx)
	opts.After = strings.TrimSpace(opts.After)
	opts.Cursor = strings.TrimSpace(opts.Cursor)
	return hub.followThread(ctx, f, thread, opts, options)
}

// TranscriptCheckpoint captures the live changelog position before a snapshot
// read. Finish closes the underlying subscription when the snapshot is sent.
func TranscriptCheckpoint(ctx context.Context, db *database.DB, id string) (cursor string, finish func(), err error) {
	followCtx, cancel := context.WithCancel(ctx)
	events, err := Follow(followCtx, db, id, FollowOptions{})
	if err != nil {
		cancel()
		return "", nil, err
	}
	finish = func() {
		cancel()
		for range events {
		}
	}
	select {
	case first, open := <-events:
		if open && first.State != nil && first.Cursor != "" {
			return first.Cursor, finish, nil
		}
		finish()
		if first.Err != nil {
			return "", nil, first.Err
		}
		return "", nil, fmt.Errorf("session %s follow ended before producing a checkpoint", id)
	case <-ctx.Done():
		finish()
		return "", nil, ctx.Err()
	}
}

type follower struct {
	db           *database.DB
	identity     string
	owners       map[string]database.SessionOverview
	state        *FollowState
	tail         *transcriptTail
	source       *followSource
	materializer *ordered.Materializer[session.Message]
	options      *TranscriptOptions
	streamID     string
	changeCursor string
}

func promptRunPlaceholderIDs(ctx context.Context, db *database.DB, sessionID uuid.UUID) (map[string]bool, error) {
	runs, err := sessionPromptRuns(ctx, db, sessionID)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	if len(runs) > 0 {
		for _, role := range []string{"user", "assistant"} {
			ids[load.PromptRunMessageID(runs[0].ID.String(), role)] = true
		}
	}
	return ids, nil
}

// cycle re-reads the thread once and returns the events it produced, and
// whether the session has reached a terminal lifecycle.
func (f *follower) cycle(ctx context.Context, sub *sessionSubscription) ([]FollowEvent, bool, error) {
	thread, err := f.resolve(ctx)
	if err != nil {
		return nil, false, err
	}
	updates, err := f.source.prepare(ctx, thread, sub)
	if err != nil {
		return nil, false, fmt.Errorf("follow Captain session %s: %w", f.identity, err)
	}
	previous, _ := f.materializer.Active(f.identity)
	page, err := f.materializer.Replay(ctx, f.identity, updates...)
	if errors.Is(err, ordered.ErrPageCursorExpired) || errors.Is(err, ordered.ErrGenerationChanged) {
		return nil, false, ErrTranscriptCursorExpired
	}
	if err != nil {
		return nil, false, err
	}
	records := page.Updates
	if page.Reset {
		if f.source.external != nil && (previous.Generation != "" || !page.TotalKnown && len(page.Rows) >= ordered.DefaultLookback || page.Total > int64(len(page.Rows))) {
			return nil, false, ErrTranscriptCursorExpired
		}
		records = updates
		if previous.Generation != page.Generation {
			records = handoverUpdates(previous.Rows, page.Rows)
		}
	}
	pending, err := f.changedEvents(ctx, page, records)
	if err != nil {
		return nil, false, err
	}
	facets, err := f.facets(ctx, thread)
	if err != nil {
		return nil, false, err
	}
	overview := thread.primary.Session
	state := FollowState{
		Revision: overview.StateVersion, LifecycleStatus: overview.LifecycleStatus, ActivityState: overview.ActivityState,
		Facets: facets,
	}
	if f.state == nil || *f.state != state {
		f.state = &state
		pending = append(pending, FollowEvent{State: &state, Cursor: f.eventCursor()})
	} else if page.Reset {
		pending = append(pending, FollowEvent{State: &state, Cursor: f.eventCursor()})
	}
	return pending, terminalLifecycles[state.LifecycleStatus], nil
}

func messageEvents(rows []ordered.Record[session.Message]) []FollowEvent {
	events := make([]FollowEvent, len(rows))
	for i := range rows {
		events[i].Message = &rows[i].Value
	}
	return events
}
