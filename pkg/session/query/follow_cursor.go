package query

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache"
	"github.com/flanksource/clicky/cache/ordered"
)

var ErrTranscriptCursorExpired = errors.New("session transcript cursor expired")

func (f *follower) SizeBytes() int64 {
	bytes := int64(256 + len(f.source.fileVersions)*192)
	for _, rows := range f.source.versions {
		bytes += int64(64 + len(rows)*128)
	}
	page, _ := f.materializer.Active(f.identity)
	for _, record := range page.Rows {
		message := record.Value
		bytes += int64(256 + len(message.ID) + len(message.Raw))
		for _, part := range message.Parts {
			bytes += int64(192 + len(part.Text) + len(part.URL) + len(part.Input) + len(part.Output) + len(part.Data) + len(part.ErrorText))
		}
	}
	return bytes
}

func (f *follower) eventCursor() string {
	if f.changeCursor == "" {
		return f.streamID + "/0-0"
	}
	return f.streamID + "/" + f.changeCursor
}

func (f *follower) changedEvents(ctx context.Context, page ordered.Page[session.Message], rows []ordered.Record[session.Message]) ([]FollowEvent, error) {
	cursor := f.changeCursor
	f.changeCursor = page.ChangeCursor
	if len(page.Changes) == 0 {
		return nil, nil
	}
	if page.Reset {
		return messageEvents(rows), nil
	}
	entries, err := f.changeEntries(ctx, cursor, len(page.Changes))
	if errors.Is(err, ErrTranscriptCursorExpired) && len(page.Changes) == ordered.MaxPageSize {
		entries, err = f.changeEntries(ctx, "", len(page.Changes))
	}
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*session.Message, len(rows))
	for i := range rows {
		byID[rows[i].Cursor.ID] = &rows[i].Value
	}
	events := make([]FollowEvent, 0, len(rows))
	for _, entry := range entries {
		if message := byID[entry.Change.Key]; message != nil {
			events = append(events, FollowEvent{Message: message, Cursor: f.streamID + "/" + entry.Cursor})
		}
	}
	return events, nil
}

func (f *follower) changeEntries(ctx context.Context, after string, limit int) ([]cache.ChangeEntry, error) {
	feed, err := f.materializer.Changes(f.identity)
	if err != nil {
		return nil, err
	}
	entries, err := feed.Store.ReadChanges(ctx, cache.ChangeRead{Key: feed.Key, After: after, Limit: limit, FromEmpty: after == "0-0"})
	if errors.Is(err, cache.ErrInvalidChangeCursor) || errors.Is(err, cache.ErrChangeCursorExpired) {
		return nil, ErrTranscriptCursorExpired
	}
	return entries, err
}

func (f *follower) resumeEvents(ctx context.Context, encoded string) ([]FollowEvent, error) {
	stream, cursor, ok := strings.Cut(encoded, "/")
	if !ok || stream != f.streamID || cursor == "" {
		return nil, ErrTranscriptCursorExpired
	}
	var resumed []FollowEvent
	for {
		entries, err := f.changeEntries(ctx, cursor, ordered.MaxPageSize)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.Change.Kind == cache.Dropped || entry.Reset != nil {
				return nil, ErrTranscriptCursorExpired
			}
			cursor = entry.Cursor
			if entry.Change.Kind == cache.Removed || entry.Change.Kind == cache.Touched {
				continue
			}
			message, err := f.source.messageByID(ctx, entry.Change.Key)
			if err != nil {
				return nil, fmt.Errorf("resume Captain message %s: %w", entry.Change.Key, err)
			}
			if message != nil {
				resumed = append(resumed, FollowEvent{Message: message, Cursor: f.streamID + "/" + cursor})
			}
		}
		if len(entries) < ordered.MaxPageSize {
			return append(resumed, FollowEvent{State: f.state, Cursor: f.eventCursor()}), nil
		}
	}
}
