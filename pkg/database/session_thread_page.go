package database

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type ThreadMessagePosition struct {
	OccurredAt *time.Time
	SessionID  uuid.UUID
	Sequence   int64
}

type ThreadTranscriptPage struct {
	RootID uuid.UUID
	Before *ThreadMessagePosition
	After  *ThreadMessagePosition
	Offset int
	Limit  int
	Newest bool
}

const threadMessageOrder = "COALESCE(occurred_at, 'infinity'::timestamptz), session_id, sequence"

func (db *DB) ReadThreadTranscriptPage(ctx context.Context, page ThreadTranscriptPage) ([]TranscriptMessage, error) {
	if page.RootID == uuid.Nil || page.Offset < 0 || page.Limit < 1 || page.Limit > 256 || (page.Before != nil && page.After != nil) {
		return nil, fmt.Errorf("%w: invalid thread transcript page", ErrInvalidSession)
	}
	query := db.threadQuery(ctx, page.RootID, &TranscriptMessage{})
	if p := page.Before; p != nil {
		query = query.Where("("+threadMessageOrder+") < (COALESCE(?::timestamptz, 'infinity'::timestamptz), ?, ?)", p.OccurredAt, p.SessionID, p.Sequence)
	}
	if p := page.After; p != nil {
		query = query.Where("("+threadMessageOrder+") > (COALESCE(?::timestamptz, 'infinity'::timestamptz), ?, ?)", p.OccurredAt, p.SessionID, p.Sequence)
	}
	if page.Newest {
		query = query.Order("occurred_at DESC NULLS FIRST, session_id DESC, sequence DESC")
	} else {
		query = query.Order("occurred_at NULLS LAST, session_id, sequence")
	}
	var rows []TranscriptMessage
	if err := query.Limit(page.Limit).Offset(page.Offset).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("page Captain thread %s transcript: %w", page.RootID, err)
	}
	if page.Newest {
		slices.Reverse(rows)
	}
	return rows, nil
}

// CountThreadTranscriptMessages reads the persisted counts for each session in a thread.
func (db *DB) CountThreadTranscriptMessages(ctx context.Context, rootID uuid.UUID) (int, error) {
	var count int
	err := db.gorm.WithContext(ctx).Model(&SessionOverview{}).Select("COALESCE(sum(message_count), 0)").
		Where(db.threadSessionScopePredicate(), rootID, rootID, rootID).Scan(&count).Error
	if err != nil {
		return 0, fmt.Errorf("count Captain thread %s transcript messages: %w", rootID, err)
	}
	return count, nil
}

func (db *DB) FindThreadMessagePosition(ctx context.Context, rootID uuid.UUID, messageID string) (*ThreadMessagePosition, error) {
	var rows []ThreadMessagePosition
	if err := db.threadMessageQuery(ctx, rootID, messageID).Select("occurred_at, session_id, sequence").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("find Captain thread %s message %q: %w", rootID, messageID, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

func (db *DB) ReadThreadTranscriptMessage(ctx context.Context, rootID uuid.UUID, messageID string) (*TranscriptMessage, error) {
	var rows []TranscriptMessage
	if err := db.threadMessageQuery(ctx, rootID, messageID).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read Captain thread %s message %q: %w", rootID, messageID, err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

func (db *DB) threadMessageQuery(ctx context.Context, rootID uuid.UUID, messageID string) *gorm.DB {
	key := db.threadQuery(ctx, rootID, &TranscriptMessage{}).Order("occurred_at NULLS LAST, session_id, sequence").Limit(1)
	if id, err := uuid.Parse(messageID); err == nil && id.String() == messageID {
		return key.Where("provider_message_id = ? OR (provider_message_id IS NULL AND id = ?)", messageID, id)
	}
	return key.Where("provider_message_id = ?", messageID)
}

type ThreadMessageRevision struct {
	ID        uuid.UUID
	SessionID uuid.UUID
	Version   string
}

// ThreadMessageRevisions reads tuple versions without materializing message parts.
// The insert timestamp cannot identify edits to existing rows.
func (db *DB) ThreadMessageRevisions(ctx context.Context, rootID uuid.UUID, owners []string) ([]ThreadMessageRevision, error) {
	var rows []ThreadMessageRevision
	scan := db.threadQuery(ctx, rootID, &messageRecord{}).
		Select("id, session_id, model_call_id, xmin::text AS transaction_id, ctid::text AS tuple_id")
	if len(owners) > 0 {
		scan = scan.Where("session_id IN ?", owners)
	}
	query := db.gorm.WithContext(ctx).Table("(?) AS message", scan)
	err := query.Select("message.id, message.session_id, concat_ws('/', message.transaction_id, message.tuple_id, model.xmin::text, model.ctid::text) AS version").
		Joins("LEFT JOIN " + db.Relation("captain_model_calls") + " model ON model.id = message.model_call_id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("read Captain thread %s message revisions: %w", rootID, err)
	}
	return rows, nil
}

func (db *DB) ReadChangedThreadMessages(ctx context.Context, rootID uuid.UUID, ids []uuid.UUID) ([]TranscriptMessage, error) {
	var rows []TranscriptMessage
	for batch := range slices.Chunk(ids, 1000) {
		var changed []TranscriptMessage
		if err := db.threadQuery(ctx, rootID, &TranscriptMessage{}).Where("id IN ?", batch).Find(&changed).Error; err != nil {
			return nil, fmt.Errorf("read changed Captain thread %s messages: %w", rootID, err)
		}
		rows = append(rows, changed...)
	}
	return rows, nil
}
