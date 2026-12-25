package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	TurnRequestStateDelivered TurnRequestState = "delivered"
	PromptAccepted            TurnRequestState = "accepted"
	PromptUnresolved          TurnRequestState = "unresolved"
	promptColumns                              = "id, session_id, turn_id, state, idempotency_key, request, expires_at, created_at, version"
)

func SamePromptContent(a, b map[string]any) bool {
	for _, field := range []string{"messages", "context", "contextItems"} {
		if !reflect.DeepEqual(a[field], b[field]) {
			return false
		}
	}
	return true
}

func (db *DB) EnqueuePrompt(ctx context.Context, input TurnRequest) (*TurnRequest, error) {
	if input.SessionID == uuid.Nil || input.IdempotencyKey == "" || input.ExpiresAt == nil || !input.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("%w: prompt requires session, message id and future expiry", ErrTurnRequestInvalid)
	}
	row := turnRequestRecord{ID: uuid.New(), SessionID: input.SessionID, State: TurnRequestStatePending,
		IdempotencyKey: &input.IdempotencyKey, Request: input.Request, ExpiresAt: input.ExpiresAt}
	table := db.gorm.WithContext(ctx).Table(db.Relation("captain_queued_prompts"))
	result := table.Session(&gorm.Session{}).Select("id", "session_id", "state", "idempotency_key", "request", "expires_at", "created_at").Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return nil, fmt.Errorf("queue prompt: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		row = turnRequestRecord{}
		if err := table.Select(promptColumns).Where("session_id = ? AND idempotency_key = ?", input.SessionID, input.IdempotencyKey).First(&row).Error; err != nil {
			return nil, err
		}
		if !SamePromptContent(row.Request, input.Request) || !row.ExpiresAt.After(time.Now()) {
			return nil, ErrTurnRequestConflict
		}
	}
	entry := turnRequestFromRecord(row)
	return &entry, nil
}

func (db *DB) PendingPrompts(ctx context.Context, sessionID uuid.UUID) ([]TurnRequest, error) {
	var rows []turnRequestRecord
	err := db.gorm.WithContext(ctx).Table(db.Relation("captain_queued_prompts")).Select(promptColumns).
		Where("session_id = ? AND (state = 'accepted' OR (state = 'pending' AND expires_at > clock_timestamp()))", sessionID).
		Order("created_at, id").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	result := make([]TurnRequest, len(rows))
	for i, row := range rows {
		result[i] = turnRequestFromRecord(row)
	}
	return result, nil
}

func (db *DB) UnresolvedPrompts(ctx context.Context, sessionID uuid.UUID) ([]string, error) {
	var ids []string
	err := db.gorm.WithContext(ctx).Raw(`SELECT request->'messages'->0->>'id'
		FROM `+db.Relation("captain_queued_prompts")+` WHERE session_id=? AND state='unresolved' ORDER BY created_at,id`, sessionID).Scan(&ids).Error
	return ids, err
}

// ExpirePrompts skips locked setup and never expires unresolved sends.
func (db *DB) ExpirePrompts(ctx context.Context, sessionID uuid.UUID) error {
	return db.gorm.WithContext(ctx).Exec(`UPDATE `+db.Relation("captain_queued_prompts")+` SET state='expired', version=version+1
		WHERE id IN (SELECT id FROM `+db.Relation("captain_queued_prompts")+` WHERE session_id=? AND state='pending'
			AND expires_at <= clock_timestamp() FOR UPDATE SKIP LOCKED)`, sessionID).Error
}

// Setup holds a transaction lock. Commit PromptUnresolved before dispatch so
// losing the worker after a provider call cannot make the prompt retryable.
type PromptClaim struct {
	tx *gorm.DB
	id uuid.UUID
}

func (db *DB) ClaimPrompt(ctx context.Context, entry TurnRequest) (*PromptClaim, error) {
	tx := db.gorm.WithContext(ctx).Begin()
	if tx.Error != nil {
		return nil, tx.Error
	}
	var id uuid.UUID
	err := tx.Raw(`SELECT id FROM `+db.Relation("captain_queued_prompts")+` WHERE id=? AND session_id=? AND version=? AND state='pending'
		AND expires_at > clock_timestamp() FOR UPDATE SKIP LOCKED`, entry.ID, entry.SessionID, entry.Version).Row().Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrTurnRequestConflict
		}
		return nil, errors.Join(err, tx.Rollback().Error)
	}
	return &PromptClaim{tx: tx, id: id}, nil
}

func (c *PromptClaim) Release() error { return c.tx.Rollback().Error }

func (c *PromptClaim) Commit(entry TurnRequest) error {
	if entry.ID != c.id {
		return errors.Join(ErrTurnRequestConflict, c.Release())
	}
	if err := changePrompt(c.tx, entry, TurnRequestStatePending); err != nil {
		return errors.Join(err, c.Release())
	}
	return c.tx.Commit().Error
}

func (db *DB) ChangePrompt(ctx context.Context, entry TurnRequest, from TurnRequestState) error {
	return changePrompt(db.gorm.WithContext(ctx), entry, from)
}

func changePrompt(tx *gorm.DB, entry TurnRequest, from TurnRequestState) error {
	prompts := relation(tx, "captain_queued_prompts")
	result := tx.Exec(`UPDATE `+prompts+` SET state=?, turn_id=?, version=version+1
		WHERE id IN (SELECT id FROM `+prompts+` WHERE id=? AND session_id=? AND version=? AND state=?
		FOR UPDATE SKIP LOCKED)`, entry.State, entry.TurnID, entry.ID, entry.SessionID, entry.Version, from)
	if result.Error != nil {
		return fmt.Errorf("update queued prompt: %w", result.Error)
	}
	if result.RowsAffected != 1 {
		return ErrTurnRequestConflict
	}
	return nil
}
