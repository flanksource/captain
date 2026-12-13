package query

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/google/uuid"
)

const DefaultTranscriptPageSize = 100
const MaxTranscriptPageSize = ordered.MaxPageSize

type TranscriptWindowOptions struct {
	Before string
	Offset int
	Limit  int
	Tail   int
}

// ReadTranscriptWindow pages one thread's canonical source. A provider snapshot
// supplied by the view composer lets the metadata and page share one parse.
func ReadTranscriptWindow(ctx context.Context, db *database.DB, folded FoldedOverview, provider *session.Session, opts TranscriptWindowOptions) ([]session.Message, int, error) {
	if options := transcriptOptionsFromContext(ctx); options != nil && options.Source != nil {
		return orderedTranscriptWindow(ctx, options.Source, folded.Session.ID.String(), opts)
	}
	if provider != nil {
		messages := session.ConversationalMessages(provider.Messages)
		window, err := messageWindow(messages, opts)
		return window, len(messages), err
	}
	root := transcriptOverview(folded)
	request := database.ThreadTranscriptPage{RootID: root.ID, Offset: opts.Offset, Limit: opts.Limit}
	if opts.Tail > 0 {
		request.Newest, request.Offset, request.Limit = true, 0, opts.Tail
	}
	if opts.Before != "" {
		var err error
		request.Before, err = db.FindThreadMessagePosition(ctx, root.ID, opts.Before)
		if err != nil {
			return nil, 0, err
		}
		if request.Before == nil {
			return nil, 0, unknownMessageCursor(opts.Before)
		}
		request.Newest = true
	}
	rows, err := db.ReadThreadTranscriptPage(ctx, request)
	if err != nil {
		return nil, 0, err
	}
	messages, err := projectSessionMessages(rows)
	if err != nil {
		return nil, 0, err
	}
	count := int(root.MessageCount)
	if root.AgentCount > 0 || root.ParentSessionID == nil {
		count, err = db.CountThreadTranscriptMessages(ctx, root.ID)
	}
	return messages, max(count, len(messages)), err
}

func transcriptOverview(folded FoldedOverview) database.SessionOverview {
	if folded.Session.MessageCount == 0 && folded.Transcript != nil {
		return *folded.Transcript
	}
	return folded.Session
}

func messageWindow(messages []session.Message, opts TranscriptWindowOptions) ([]session.Message, error) {
	if opts.Before != "" {
		cursor := slices.IndexFunc(messages, func(message session.Message) bool { return message.ID == opts.Before })
		if cursor < 0 {
			return nil, unknownMessageCursor(opts.Before)
		}
		messages, opts.Tail = messages[:cursor], opts.Limit
	}
	if opts.Tail > 0 {
		return messages[max(0, len(messages)-opts.Tail):], nil
	}
	messages = messages[min(len(messages), opts.Offset):]
	if opts.Limit > 0 && opts.Before == "" {
		messages = messages[:min(len(messages), opts.Limit)]
	}
	return messages, nil
}

func unknownMessageCursor(id string) error {
	return fmt.Errorf("%w: no message %q in the session", database.ErrInvalidSession, id)
}

func postgresMessageCursor(row database.TranscriptMessage, id string) ordered.Cursor {
	order := int64(math.MaxInt64)
	if row.OccurredAt != nil {
		order = row.OccurredAt.UnixMicro()
	}
	return ordered.Cursor{Order: order, Tie: fmt.Sprintf("%s/%016x", row.SessionID, uint64(row.Sequence)^(1<<63)), ID: id}
}

func postgresMessagePosition(cursor *ordered.Cursor) (*database.ThreadMessagePosition, error) {
	if cursor == nil || cursor.Order == math.MinInt64 && cursor.ID == "start" {
		return nil, nil
	}
	owner, sequence, _ := strings.Cut(cursor.Tie, "/")
	ownerID, err := uuid.Parse(owner)
	if err != nil {
		return nil, fmt.Errorf("message cursor session %q: %w", owner, err)
	}
	unsigned, err := strconv.ParseUint(sequence, 16, 64)
	if err != nil {
		return nil, fmt.Errorf("message cursor sequence %q: %w", sequence, err)
	}
	position := &database.ThreadMessagePosition{SessionID: ownerID, Sequence: int64(unsigned ^ (1 << 63))}
	if cursor.Order != math.MaxInt64 {
		occurredAt := time.UnixMicro(cursor.Order)
		position.OccurredAt = &occurredAt
	}
	return position, nil
}
