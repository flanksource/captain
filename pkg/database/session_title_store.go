package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// SessionTitleSource records who named a session, which is what decides whether
// a later writer is allowed to rename it.
type SessionTitleSource string

const (
	// SessionTitleDerived is a title inferred from the opening prompt. It only
	// ever fills a blank, so a real title is never demoted back to a guess.
	SessionTitleDerived SessionTitleSource = "derived"
	// SessionTitleAI is a title the agent chose for itself. It replaces a derived
	// title but never a person's.
	SessionTitleAI     SessionTitleSource = "ai"
	SessionTitleNative SessionTitleSource = "native"
	// SessionTitleUser is an explicit rename and always wins.
	SessionTitleUser SessionTitleSource = "user"
)

// SessionTitleSourceKey is where the source is kept inside the session metadata.
const SessionTitleSourceKey = "titleSource"

type SetSessionTitleInput struct {
	ID     uuid.UUID
	Title  string
	Source SessionTitleSource
}

// SetSessionTitle renames a session when the incoming source outranks the one
// already stored (user > native > ai > derived). The precedence lives in the UPDATE's
// WHERE clause so concurrent writers cannot interleave a read and a write, and
// a losing write is a no-op rather than an error. Titles are not state, so this
// deliberately leaves state_version alone.
func (db *DB) SetSessionTitle(ctx context.Context, input SetSessionTitleInput) (*Session, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	if input.ID == uuid.Nil {
		return nil, fmt.Errorf("%w: session ID is required", ErrInvalidSession)
	}
	if strings.TrimSpace(input.Title) == "" {
		return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalidSession)
	}
	if err := db.writeTitle(ctx, input); err != nil {
		return nil, err
	}
	return db.GetSession(ctx, input.ID)
}

func (db *DB) writeTitle(ctx context.Context, input SetSessionTitleInput) error {
	title := strings.Join(strings.Fields(input.Title), " ")
	query := db.gorm.WithContext(ctx).Model(&sessionRecord{}).Where("id = ?", input.ID)
	switch input.Source {
	case SessionTitleDerived:
		query = query.Where("title IS NULL OR title = ''")
	case SessionTitleAI:
		query = query.Where("COALESCE(metadata->>'titleSource','') <> 'native' AND COALESCE(metadata->>'name','') = ''")
		fallthrough
	case SessionTitleNative:
		query = query.Where("COALESCE(metadata->>?, '') <> ?", SessionTitleSourceKey, string(SessionTitleUser))
	case SessionTitleUser:
	default:
		return fmt.Errorf("%w: unknown title source %q", ErrInvalidSession, input.Source)
	}
	result := query.Where("(title IS DISTINCT FROM ? OR metadata->>'titleSource' IS DISTINCT FROM ?)", title, string(input.Source)).Updates(map[string]any{
		"title": title,
		"metadata": gorm.Expr("metadata || jsonb_build_object(?::text, ?::text)",
			SessionTitleSourceKey, string(input.Source)),
	})
	if result.Error != nil {
		return fmt.Errorf("set Captain session title: %w", result.Error)
	}
	return nil
}

// SyncCodexTitles updates only changed threads on this host, including terminal sessions.
func (db *DB) SyncCodexTitles(ctx context.Context, host string, names map[string]string) error {
	if len(names) == 0 {
		return nil
	}
	normalized := make(map[string]string, len(names))
	for id, title := range names {
		normalized[id] = strings.Join(strings.Fields(title), " ")
		if id == "" || normalized[id] == "" {
			return fmt.Errorf("%w: Codex thread ID and name are required", ErrInvalidSession)
		}
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	return db.gorm.WithContext(ctx).Exec(`UPDATE `+db.Relation("captain_sessions")+` AS s
 SET title=n.value, metadata=s.metadata || '{"titleSource":"native"}'::jsonb
 FROM jsonb_each_text(?::jsonb) AS n
 WHERE s.source='codex' AND s.host_id=? AND s.provider_session_id=n.key
 AND COALESCE(s.metadata->>'titleSource','') <> 'user'
 AND (s.title IS DISTINCT FROM n.value OR s.metadata->>'titleSource' IS DISTINCT FROM 'native')`, string(payload), host).Error
}
