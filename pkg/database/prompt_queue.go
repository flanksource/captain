package database

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const TurnRequestStateDelivered TurnRequestState = "delivered"

func (db *DB) EnqueuePrompt(ctx context.Context, input TurnRequest) (*TurnRequest, error) {
	if input.SessionID == uuid.Nil || input.IdempotencyKey == "" || input.ExpiresAt == nil || !input.ExpiresAt.After(time.Now()) {
		return nil, fmt.Errorf("%w: prompt requires session, message id and future expiry", ErrTurnRequestInvalid)
	}
	row := turnRequestRecord{ID: uuid.New(), SessionID: input.SessionID, Kind: "prompt", State: TurnRequestStatePending,
		IdempotencyKey: &input.IdempotencyKey, Request: input.Request, ExpiresAt: input.ExpiresAt}
	result := db.gorm.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil {
		return nil, fmt.Errorf("queue prompt: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		row = turnRequestRecord{}
		if err := db.gorm.WithContext(ctx).Where("session_id = ? AND kind = 'prompt' AND idempotency_key = ?", input.SessionID, input.IdempotencyKey).First(&row).Error; err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(row.Request, input.Request) {
			return nil, fmt.Errorf("%w: prompt id reused for different content", ErrTurnRequestConflict)
		}
	}
	entry := turnRequestFromRecord(row)
	return &entry, nil
}

func (db *DB) PendingPrompts(ctx context.Context, sessionID uuid.UUID) ([]TurnRequest, error) {
	table := db.gorm.WithContext(ctx).Model(&turnRequestRecord{}).Where("session_id = ? AND kind = 'prompt' AND state = 'pending'", sessionID)
	if err := table.Session(&gorm.Session{}).Where("expires_at <= clock_timestamp()").Update("state", TurnRequestStateExpired).Error; err != nil {
		return nil, err
	}
	var rows []turnRequestRecord
	if err := table.Order("created_at, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]TurnRequest, len(rows))
	for i, row := range rows {
		result[i] = turnRequestFromRecord(row)
	}
	return result, nil
}

// ChangePrompt uses the trigger-maintained version to serialize competing tabs
// and workers. The claim is committed before making any provider call.
func (db *DB) ChangePrompt(ctx context.Context, entry TurnRequest) error {
	query := db.gorm.WithContext(ctx).Model(&turnRequestRecord{}).Where("id = ? AND session_id = ? AND kind = 'prompt' AND state = 'pending' AND version = ?", entry.ID, entry.SessionID, entry.Version)
	if entry.State == TurnRequestStatePending {
		query = query.Where("expires_at > clock_timestamp()")
	}
	row := turnRequestRecord{State: entry.State, Response: entry.Response, TurnID: entry.TurnID, PromptRunID: entry.PromptRunID, ExpiresAt: entry.ExpiresAt}
	updated := query.Select("state", "response", "turn_id", "prompt_run_id", "expires_at").Updates(&row)
	if updated.Error != nil {
		return fmt.Errorf("update queued prompt: %w", updated.Error)
	}
	if updated.RowsAffected != 1 {
		return fmt.Errorf("%w: prompt already claimed, resolved or expired", ErrTurnRequestConflict)
	}
	return nil
}
