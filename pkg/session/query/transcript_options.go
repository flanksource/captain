package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/recordstore"
	recordordered "github.com/flanksource/commons-db/recordstore/ordered"
)

// TranscriptOptions selects a read source for canonical Captain session IDs.
// With no source, Captain reads provider files and PostgreSQL.
type TranscriptOptions struct {
	Source   ordered.Source[session.Message]
	Lookback int
}

type transcriptOptionsKey struct{}
type transcriptNamespaceKey struct{}

// WithTranscriptNamespace scopes retained transcript changelogs to one host tenant.
func WithTranscriptNamespace(ctx context.Context, namespace string) context.Context {
	return context.WithValue(ctx, transcriptNamespaceKey{}, namespace)
}

func transcriptNamespace(ctx context.Context) string {
	namespace, _ := ctx.Value(transcriptNamespaceKey{}).(string)
	return namespace
}

func WithTranscriptOptions(ctx context.Context, options *TranscriptOptions) context.Context {
	return context.WithValue(ctx, transcriptOptionsKey{}, options)
}

func transcriptOptionsFromContext(ctx context.Context) *TranscriptOptions {
	options, _ := ctx.Value(transcriptOptionsKey{}).(*TranscriptOptions)
	return options
}

func UsesConfiguredTranscript(ctx context.Context) bool {
	options := transcriptOptionsFromContext(ctx)
	return options != nil && options.Source != nil
}

// TranscriptRecordSource reads canonical messages from a recordstore stream.
// Each row uses the canonical message JSON fields, with id as its logical key.
// Both recordstore SQLite and NDJSON backends implement PageReader.
func TranscriptRecordSource(reader recordstore.PageReader) (ordered.Source[session.Message], error) {
	source, err := recordordered.New(reader, func(_ int64, row recordstore.Row) (ordered.Record[session.Message], error) {
		raw, err := json.Marshal(row)
		if err != nil {
			return ordered.Record[session.Message]{}, fmt.Errorf("encode transcript record: %w", err)
		}
		var message session.Message
		if err := json.Unmarshal(raw, &message); err != nil {
			return ordered.Record[session.Message]{}, fmt.Errorf("decode transcript record: %w", err)
		}
		if message.ID == "" || message.Role == "" {
			return ordered.Record[session.Message]{}, fmt.Errorf("transcript record requires a message ID and role")
		}
		return ordered.Record[session.Message]{Cursor: ordered.Cursor{ID: message.ID}, Value: message}, nil
	})
	if err != nil {
		return nil, err
	}
	return recordTranscriptSource{native: source, reader: reader}, nil
}

type recordTranscriptSource struct {
	native ordered.Source[session.Message]
	reader recordstore.PageReader
}

func (s recordTranscriptSource) Read(ctx context.Context, opts ordered.ReadRequest) (ordered.Page[session.Message], error) {
	if err := opts.Validate(); err != nil {
		return ordered.Page[session.Message]{}, err
	}
	if opts.After != nil && opts.After.Order == math.MinInt64 && opts.After.ID == "start" {
		page, err := s.reader.ReadPage(ctx, opts.Partition, recordstore.PageRequest{Limit: 1})
		if errors.Is(err, recordstore.ErrNotFound) {
			return ordered.Page[session.Message]{}, nil
		}
		if err != nil {
			return ordered.Page[session.Message]{}, err
		}
		opts.After = &ordered.Cursor{Order: page.Meta.LowSeq - 1, ID: "start"}
	}
	return s.readLatest(ctx, opts)
}

func (s recordTranscriptSource) readLatest(ctx context.Context, req ordered.ReadRequest) (ordered.Page[session.Message], error) {
	limit, forward := req.Limit, req.After != nil
	fromTail := req.Before == nil && req.After == nil
	byID := make(map[string]ordered.Record[session.Message], limit)
	var result ordered.Page[session.Message]
	physicalRows := 0
	boundary := ""
	if req.Before != nil {
		boundary = req.Before.ID
	}
	for len(byID) < limit {
		page, err := s.native.Read(ctx, req)
		if err != nil {
			return result, err
		}
		result.Generation, result.Total, result.TotalKnown = page.Generation, page.Total, page.TotalKnown
		physicalRows += len(page.Rows)
		for _, row := range page.Rows {
			prior, exists := byID[row.Cursor.ID]
			if row.Cursor.ID != boundary && (!exists || row.Cursor.Compare(prior.Cursor) > 0) {
				byID[row.Cursor.ID] = row
			}
		}
		if len(page.Rows) < req.Limit {
			break
		}
		req.Generation = page.Generation
		if forward {
			req.After = &page.Rows[len(page.Rows)-1].Cursor
		} else {
			req.Before = &page.Rows[0].Cursor
		}
	}
	for _, row := range byID {
		result.Rows = append(result.Rows, row)
	}
	slices.SortFunc(result.Rows, func(a, b ordered.Record[session.Message]) int { return a.Cursor.Compare(b.Cursor) })
	if len(result.Rows) > limit {
		if forward {
			result.Rows = result.Rows[:limit]
		} else {
			result.Rows = result.Rows[len(result.Rows)-limit:]
		}
	}
	if duplicates := physicalRows - len(byID); duplicates > 0 {
		result.TotalKnown = result.TotalKnown && fromTail && int64(physicalRows) == result.Total
		result.Total = max(int64(len(byID)), result.Total-int64(duplicates))
	}
	return result, nil
}
