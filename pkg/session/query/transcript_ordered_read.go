package query

import (
	"context"
	"math"
	"slices"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
)

func orderedTranscriptWindow(ctx context.Context, source ordered.Source[session.Message], partition string, opts TranscriptWindowOptions) ([]session.Message, int, error) {
	request := ordered.ReadRequest{Partition: partition, Limit: ordered.MaxPageSize}
	if opts.Before == "" && opts.Tail == 0 && opts.Limit > 0 {
		request.After = &ordered.Cursor{Order: math.MinInt64, ID: "start"}
		return readOrderedTranscriptForward(ctx, source, request, opts.Limit, opts.Offset)
	}
	newerIDs := make(map[string]struct{})
	if opts.Before != "" {
		record, err := findOrderedRecord(ctx, source, &request, opts.Before, newerIDs)
		if err != nil {
			return nil, 0, err
		}
		if record == nil {
			return nil, 0, unknownMessageCursor(opts.Before)
		}
		request.Before = &record.Cursor
	} else if opts.Tail > 0 {
		opts.Limit, opts.Offset = opts.Tail, 0
	}
	return readOrderedTranscriptBackward(ctx, source, request, opts, newerIDs)
}

func readOrderedTranscriptForward(ctx context.Context, source ordered.Source[session.Message], req ordered.ReadRequest, limit, skip int) ([]session.Message, int, error) {
	var messages []session.Message
	total := 0
	for len(messages) < limit {
		req.Limit = min(ordered.MaxPageSize, limit-len(messages)+min(skip, ordered.MaxPageSize))
		page, err := source.Read(ctx, req)
		if err != nil {
			return nil, 0, err
		}
		total = int(page.Total)
		omit := min(skip, len(page.Rows))
		skip -= omit
		for _, row := range page.Rows[omit:] {
			messages = append(messages, row.Value)
		}
		if len(page.Rows) < req.Limit {
			break
		}
		req.After, req.Generation = &page.Rows[len(page.Rows)-1].Cursor, page.Generation
	}
	return messages, max(total, len(messages)), nil
}

func readOrderedTranscriptBackward(ctx context.Context, source ordered.Source[session.Message], req ordered.ReadRequest, opts TranscriptWindowOptions, newerIDs map[string]struct{}) ([]session.Message, int, error) {
	var messages []session.Message
	total := 0
	for opts.Limit == 0 || len(messages) < opts.Limit {
		if opts.Limit > 0 {
			req.Limit = min(ordered.MaxPageSize, opts.Limit-len(messages))
		}
		page, err := source.Read(ctx, req)
		if err != nil {
			return nil, 0, err
		}
		total = max(total, int(page.Total))
		for _, row := range slices.Backward(page.Rows) {
			if _, alreadySeen := newerIDs[row.Cursor.ID]; alreadySeen {
				continue
			}
			newerIDs[row.Cursor.ID] = struct{}{}
			messages = append(messages, row.Value)
		}
		if len(page.Rows) < req.Limit {
			break
		}
		req.Before, req.Generation = &page.Rows[0].Cursor, page.Generation
	}
	slices.Reverse(messages)
	if opts.Limit == 0 && opts.Before == "" {
		total = len(messages)
		messages = messages[min(len(messages), opts.Offset):]
	}
	return messages, max(total, len(messages)), nil
}
