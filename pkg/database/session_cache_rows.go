package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// SessionCacheRow is one session's list row together with the facts the
// session list filters on: its search text and liveness, computed by the list
// query's own SQL, so a filter over cached rows selects exactly the rows
// ListSessionSummaries would.
type SessionCacheRow struct {
	SessionListSummary
	SearchText string `gorm:"column:search_text" json:"searchText,omitempty"`
	Live       bool   `gorm:"column:live" json:"live"`
	// Activity is the list's sort key (activity_at). SessionListSummary keeps
	// it out of JSON; a cached row is stored as JSON and needs it.
	Activity time.Time `gorm:"-" json:"activityAt"`
}

const sessionCacheColumns = sessionListColumns + `,
  COALESCE(o.search_text, '') AS search_text, ` + liveSessionPredicate + ` AS live`

// ListSessionCacheRows pages the sessions matching filter,
// newest first, as ListSessionSummaries orders them.
func (db *DB) ListSessionCacheRows(ctx context.Context, filter SessionListFilter) ([]SessionCacheRow, string, error) {
	if err := db.requireGorm(); err != nil {
		return nil, "", err
	}
	limit, err := sessionListLimit(filter.Limit)
	if err != nil {
		return nil, "", err
	}
	position, err := decodeSessionListCursor(filter.Cursor)
	if err != nil {
		return nil, "", err
	}
	query := "SELECT " + sessionCacheColumns + "\n" + db.sessionListMatches() + "\n  AND " + sessionListAfterCursor +
		"\nORDER BY o.activity_at DESC, o.id DESC\nLIMIT @fetch_limit"
	var rows []SessionCacheRow
	args := sessionListArgs(filter, position, limit)
	if err := db.gorm.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return nil, "", fmt.Errorf("list Captain session cache rows: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		if next, err = EncodeSessionListCursor(rows[limit-1].ActivityAt, rows[limit-1].ID); err != nil {
			return nil, "", err
		}
	}
	for i := range rows {
		rows[i].prepare()
	}
	return rows, next, nil
}

// SessionCacheRowByID reads one matching session's cache row; found is false when
// the session is gone or is not a row the session list shows.
func (db *DB) SessionCacheRowByID(ctx context.Context, id uuid.UUID, filter SessionListFilter) (row SessionCacheRow, found bool, err error) {
	if err := db.requireGorm(); err != nil {
		return SessionCacheRow{}, false, err
	}
	query := "SELECT " + sessionCacheColumns + "\n" + db.sessionListMatches() + "\n  AND o.id = @id"
	args := append(sessionListArgs(filter, nil, 1), sql.Named("id", id))
	var rows []SessionCacheRow
	if err := db.gorm.WithContext(ctx).Raw(query, args...).Scan(&rows).Error; err != nil {
		return SessionCacheRow{}, false, fmt.Errorf("read Captain session cache row %s: %w", id, err)
	}
	if len(rows) == 0 {
		return SessionCacheRow{}, false, nil
	}
	rows[0].prepare()
	return rows[0], true, nil
}

// CountSessionSummaries counts the sessions filter matches, ignoring its
// cursor and limit.
func (db *DB) CountSessionSummaries(ctx context.Context, filter SessionListFilter) (int64, error) {
	if err := db.requireGorm(); err != nil {
		return 0, err
	}
	var total int64
	if err := db.gorm.WithContext(ctx).Raw("SELECT count(*) "+db.sessionListMatches(), sessionListArgs(filter, nil, 1)...).Scan(&total).Error; err != nil {
		return 0, fmt.Errorf("count Captain session summaries: %w", err)
	}
	return total, nil
}

func (r *SessionCacheRow) prepare() {
	r.Activity = r.ActivityAt
	r.resolveTitle()
	r.SearchText += " " + *r.Title
}
