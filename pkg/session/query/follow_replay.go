package query

import (
	"context"
	"errors"
	"maps"
	"math"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/google/uuid"
)

type fullTranscriptReplay struct {
	source    followSource
	partition string
	through   *ordered.Cursor
	state     FollowEvent
}

func (f *follower) fullReplay(ctx context.Context) (*fullTranscriptReplay, error) {
	restore, err := f.loadReplayFile()
	if err != nil {
		return nil, err
	}
	defer restore()
	page, _ := f.materializer.Active(f.identity)
	replay := &fullTranscriptReplay{source: *f.source, partition: f.identity, state: FollowEvent{State: f.state, Cursor: f.eventCursor()}}
	replay.source.follower = &follower{db: f.db, identity: f.identity, owners: maps.Clone(f.owners)}
	if len(page.Rows) > 0 {
		replay.through = &page.Rows[len(page.Rows)-1].Cursor
	}
	return replay, ctx.Err()
}

func (r *fullTranscriptReplay) send(ctx context.Context, events chan<- FollowEvent) bool {
	req := ordered.ReadRequest{Partition: r.partition, Limit: ordered.MaxPageSize, After: &ordered.Cursor{ID: "start", Order: math.MinInt64}}
	for r.through != nil {
		page, err := r.source.Read(ctx, req)
		if err != nil {
			sendFollowEvent(ctx, events, FollowEvent{Err: err})
			return false
		}
		for _, row := range page.Rows {
			if row.Cursor.Compare(*r.through) > 0 {
				return sendFollowEvent(ctx, events, r.state)
			}
			if !sendFollowEvent(ctx, events, FollowEvent{Message: &row.Value}) {
				return false
			}
		}
		if len(page.Rows) < req.Limit {
			break
		}
		req.After = &page.Rows[len(page.Rows)-1].Cursor
	}
	return sendFollowEvent(ctx, events, r.state)
}

func sendFollowEvent(ctx context.Context, events chan<- FollowEvent, event FollowEvent) bool {
	select {
	case events <- event:
		return true
	case <-ctx.Done():
		return false
	}
}

func (f *follower) initialEvents(ctx context.Context, opts FollowOptions) ([]FollowEvent, error) {
	state := FollowEvent{State: f.state, Cursor: f.eventCursor()}
	if opts.Cursor == "" && opts.After == "" && !opts.Replay {
		return []FollowEvent{state}, nil
	}
	restore, err := f.loadReplayFile()
	if err != nil {
		return nil, err
	}
	defer restore()
	if opts.Cursor != "" {
		return f.resumeEvents(ctx, opts.Cursor)
	}
	after, err := f.replayCursor(ctx, opts.After)
	if err != nil {
		return nil, err
	}
	if !opts.Replay {
		return []FollowEvent{state}, nil
	}
	if after != nil {
		page, err := f.materializer.Read(ctx, ordered.ReadRequest{Partition: f.identity, After: after, Limit: ordered.MaxPageSize})
		if errors.Is(err, ordered.ErrPageCursorExpired) || errors.Is(err, ordered.ErrGenerationChanged) {
			return nil, ErrTranscriptCursorExpired
		}
		if err != nil {
			return nil, err
		}
		if len(page.Rows) == ordered.MaxPageSize {
			next, err := f.materializer.Read(ctx, ordered.ReadRequest{Partition: f.identity, After: &page.Rows[len(page.Rows)-1].Cursor, Limit: 1})
			if err != nil {
				return nil, err
			}
			if len(next.Rows) > 0 {
				return nil, ErrTranscriptCursorExpired
			}
		}
		return append(messageEvents(page.Rows), state), nil
	}
	return f.initialTail(ctx, opts.Tail, state)
}

func (f *follower) initialTail(ctx context.Context, limit int, state FollowEvent) ([]FollowEvent, error) {
	if limit <= 0 {
		limit = DefaultTranscriptPageSize
	}
	if active, ok := f.materializer.Active(f.identity); ok && len(active.Rows) >= limit {
		return append(messageEvents(active.Rows[len(active.Rows)-limit:]), state), nil
	}
	page, err := f.materializer.Read(ctx, ordered.ReadRequest{Partition: f.identity, Limit: limit})
	if err != nil {
		return nil, err
	}
	return append(messageEvents(page.Rows), state), nil
}

func (f *follower) loadReplayFile() (func(), error) {
	if f.source.providerPath == "" || f.source.file != nil {
		return func() {}, nil
	}
	messages, err := readProviderMessages(f.source.providerPath, f.source.providerFormat)
	if err != nil {
		return nil, err
	}
	versions := f.source.fileVersions
	if _, err := f.source.prepareFile(messages); err != nil {
		return nil, err
	}
	return func() { f.source.fileVersions, f.source.file = versions, nil }, nil
}

func (f *follower) replayCursor(ctx context.Context, id string) (*ordered.Cursor, error) {
	if id == "" {
		return nil, nil
	}
	placeholders, err := promptRunPlaceholderIDs(ctx, f.db, uuid.MustParse(f.identity))
	if err != nil || placeholders[id] {
		return nil, err
	}
	if f.source.external != nil {
		cursor, err := findOrderedMessage(ctx, f.source.external, f.identity, id)
		if err != nil || cursor != nil {
			return cursor, err
		}
	} else if f.source.file != nil {
		for _, row := range f.source.file {
			if row.Cursor.ID == id {
				return &row.Cursor, nil
			}
		}
	} else {
		position, err := f.db.FindThreadMessagePosition(ctx, f.source.root, id)
		if err != nil {
			return nil, err
		}
		if position != nil {
			cursor := postgresMessageCursor(database.TranscriptMessage{OccurredAt: position.OccurredAt, SessionID: position.SessionID, Sequence: position.Sequence}, id)
			return &cursor, nil
		}
	}
	return nil, unknownMessageCursor(id)
}

func findOrderedMessage(ctx context.Context, source ordered.Source[session.Message], partition, messageID string) (*ordered.Cursor, error) {
	record, err := findOrderedRecord(ctx, source, &ordered.ReadRequest{Partition: partition}, messageID, nil)
	if err != nil || record == nil {
		return nil, err
	}
	return &record.Cursor, nil
}

func findOrderedRecord(ctx context.Context, source ordered.Source[session.Message], request *ordered.ReadRequest, messageID string, newerIDs map[string]struct{}) (*ordered.Record[session.Message], error) {
	search := ordered.ReadRequest{Partition: request.Partition, Generation: request.Generation, Limit: ordered.MaxPageSize}
	for {
		page, err := source.Read(ctx, search)
		if err != nil {
			return nil, err
		}
		for i := len(page.Rows) - 1; i >= 0; i-- {
			id := page.Rows[i].Cursor.ID
			if newerIDs != nil {
				newerIDs[id] = struct{}{}
			}
			if id == messageID {
				request.Generation = page.Generation
				return &page.Rows[i], nil
			}
		}
		if len(page.Rows) < ordered.MaxPageSize {
			return nil, nil
		}
		search.Before, search.Generation = &page.Rows[0].Cursor, page.Generation
	}
}
