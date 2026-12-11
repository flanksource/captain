package database

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm/clause"
)

func (db *DB) upsertTurnCalls(ctx context.Context, calls []modelCallRecord) error {
	if len(calls) == 0 {
		return nil
	}
	err := db.gorm.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "turn_id"}, {Name: "call_index"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"model", "provider", "mode", "effort", "stop_reason",
			"input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens", "cache_write_tokens",
			"context_tokens", "context_window_tokens", "context_free_percent",
			"input_cost", "output_cost", "reasoning_cost", "cache_read_cost", "cache_write_cost", "currency",
			"started_at", "ended_at",
		}),
		Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: `
			(captain_model_calls.model, captain_model_calls.provider, captain_model_calls.mode, captain_model_calls.effort,
			 captain_model_calls.stop_reason, captain_model_calls.input_tokens, captain_model_calls.output_tokens,
			 captain_model_calls.reasoning_tokens, captain_model_calls.cache_read_tokens,
			 captain_model_calls.cache_write_tokens, captain_model_calls.context_tokens,
			 captain_model_calls.context_window_tokens, captain_model_calls.context_free_percent, captain_model_calls.input_cost,
			 captain_model_calls.output_cost, captain_model_calls.reasoning_cost,
			 captain_model_calls.cache_read_cost, captain_model_calls.cache_write_cost,
			 captain_model_calls.currency, captain_model_calls.started_at, captain_model_calls.ended_at)
			IS DISTINCT FROM
			(excluded.model, excluded.provider, excluded.mode, excluded.effort, excluded.stop_reason,
			 excluded.input_tokens, excluded.output_tokens, excluded.reasoning_tokens,
			 excluded.cache_read_tokens, excluded.cache_write_tokens, excluded.context_tokens,
			 excluded.context_window_tokens, excluded.context_free_percent, excluded.input_cost, excluded.output_cost,
			 excluded.reasoning_cost, excluded.cache_read_cost, excluded.cache_write_cost,
			 excluded.currency, excluded.started_at, excluded.ended_at)`}}},
	}).CreateInBatches(&calls, ingestBatchSize).Error
	if err != nil {
		return fmt.Errorf("upsert %d Captain model calls: %w", len(calls), err)
	}
	return nil
}

// insertMessages writes ingested messages to the session's transcript. A
// message is keyed by its sequence (its line in the provider's file): a known
// sequence converges to the new content and keeps its id, and a new sequence
// whose provider message id another sequence already holds is skipped, as the
// unique keys of the legacy captain_messages table did.
func (db *DB) insertMessages(ctx context.Context, sessionID uuid.UUID, turnIDs map[int]uuid.UUID, messages []IngestMessage) error {
	if len(messages) == 0 {
		return nil
	}
	incoming := make([]transcriptRecord, 0, len(messages))
	for _, message := range messages {
		parts := message.PartsJSON
		if len(parts) == 0 {
			parts = []byte("[]")
		}
		if !json.Valid(parts) {
			return fmt.Errorf("insert Captain message seq %d parts: invalid JSON", message.Sequence)
		}
		if len(message.RawJSON) > 0 && !json.Valid(message.RawJSON) {
			return fmt.Errorf("insert Captain message seq %d raw: invalid JSON", message.Sequence)
		}
		record := transcriptRecord{
			ProviderMessageID: nullableTrimmed(message.ProviderMessageID), Sequence: message.Sequence,
			Role: strings.TrimSpace(message.Role), Parts: compactJSON(parts), Raw: compactJSON(message.RawJSON),
			OccurredAt: message.OccurredAt,
		}
		if message.SourceLine > 0 {
			line := message.SourceLine
			record.SourceLine = &line
		}
		if message.TurnIndex != nil {
			if turnID, ok := turnIDs[*message.TurnIndex]; ok {
				record.TurnID = &turnID
			}
		}
		incoming = append(incoming, record)
	}
	return db.updateTranscript(ctx, sessionID, func(state *transcriptState, now time.Time) ([]transcriptRecord, error) {
		var written []transcriptRecord
		for _, record := range incoming {
			if existing, ok := state.bySequence[record.Sequence]; ok {
				record.ID, record.RecordedAt, record.ProviderMessageID = existing.ID, existing.RecordedAt, existing.ProviderMessageID
				if existing.sameContent(record) {
					continue
				}
			} else {
				if record.ProviderMessageID != nil {
					if _, taken := state.byProviderID(*record.ProviderMessageID); taken {
						continue
					}
				}
				record.ID, record.RecordedAt = uuid.New(), now
			}
			state.apply(record)
			written = append(written, record)
		}
		return written, nil
	})
}

func jsonbValue(value map[string]any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	encoded, err = sanitizePostgresJSON(encoded)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func sanitizePostgresJSON(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return data, nil
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("invalid JSON")
	}
	if !bytes.Contains(data, []byte(`\u0000`)) {
		return data, nil
	}
	out := make([]byte, 0, len(data))
	inString, escaped, changed := false, false, false
	for i := 0; i < len(data); i++ {
		b := data[i]
		if !inString {
			out = append(out, b)
			if b == '"' {
				inString = true
			}
			continue
		}
		if escaped {
			out = append(out, b)
			escaped = false
			continue
		}
		if b == '"' {
			out = append(out, b)
			inString = false
			continue
		}
		if b != '\\' {
			out = append(out, b)
			continue
		}
		if i+5 < len(data) && data[i+1] == 'u' && bytes.Equal(data[i+2:i+6], []byte("0000")) {
			out = append(out, []byte(`\ufffd`)...)
			i += 5
			changed = true
			continue
		}
		out = append(out, b)
		escaped = true
	}
	if !changed {
		return data, nil
	}
	return out, nil
}
