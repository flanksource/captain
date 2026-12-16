package aichat

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
	"github.com/google/uuid"
)

type promptQueue struct {
	mu       sync.Mutex
	db       *database.DB
	session  uuid.UUID
	memory   []database.TurnRequest
	failure  string
	draining bool
}

func (s *Service) prompts(store ThreadStore, id string) *promptQueue {
	key := id
	q := &promptQueue{}
	if ds, ok := store.(*DatabaseThreadStore); ok {
		q.db = ds.db
		q.session = uuid.MustParse(id)
		key = fmt.Sprintf("%p/%s", ds.db, id)
	}
	actual, _ := s.queues.LoadOrStore(key, q)
	return actual.(*promptQueue)
}

func (q *promptQueue) pending(ctx context.Context) ([]database.TurnRequest, error) {
	if q.db != nil {
		return q.db.PendingPrompts(ctx, q.session)
	}
	var entries []database.TurnRequest
	for i := range q.memory {
		row := &q.memory[i]
		if row.State != database.TurnRequestStatePending {
			continue
		}
		if !row.ExpiresAt.After(time.Now()) {
			row.State = database.TurnRequestStateExpired
			continue
		}
		entries = append(entries, *row)
	}
	return entries, nil
}

func (q *promptQueue) enqueue(ctx context.Context, request ChatRequest, until time.Time) error {
	msg := request.Messages[0]
	data, err := json.Marshal(request)
	if err != nil {
		return err
	}
	var payload map[string]any
	if err = json.Unmarshal(data, &payload); err != nil {
		return err
	}
	entry := database.TurnRequest{ID: uuid.New(), SessionID: q.session, Kind: "prompt", IdempotencyKey: "prompt:" + msg.ID, Request: payload, State: database.TurnRequestStatePending, ExpiresAt: &until}
	if q.db != nil {
		saved, err := q.db.EnqueuePrompt(ctx, entry)
		if err != nil {
			return err
		}
		if saved.State != database.TurnRequestStatePending {
			return database.ErrTurnRequestConflict
		}
		return nil
	}
	for _, old := range q.memory {
		if old.IdempotencyKey == entry.IdempotencyKey {
			if old.State != database.TurnRequestStatePending || !reflect.DeepEqual(old.Request, payload) {
				return database.ErrTurnRequestConflict
			}
			return nil
		}
	}
	q.memory = append(q.memory, entry)
	return nil
}

func queuedRequest(row database.TurnRequest) (ChatRequest, error) {
	data, err := json.Marshal(row.Request)
	if err != nil {
		return ChatRequest{}, err
	}
	var request ChatRequest
	if err = json.Unmarshal(data, &request); err != nil {
		return request, err
	}
	if len(request.Messages) != 1 || request.Messages[0].Role != "user" || request.ThreadID == "" || "prompt:"+request.Messages[0].ID != row.IdempotencyKey {
		return request, fmt.Errorf("invalid queued prompt %s", row.ID)
	}
	return request, nil
}

func (q *promptQueue) change(ctx context.Context, row *database.TurnRequest, state database.TurnRequestState, claim string) error {
	row.State = state
	row.Response = map[string]any{"claim": claim}
	if q.db != nil {
		if err := q.db.ChangePrompt(ctx, *row); err != nil {
			return err
		}
		row.Version++
		return nil
	}
	index := slices.IndexFunc(q.memory, func(r database.TurnRequest) bool { return r.ID == row.ID })
	if index < 0 || q.memory[index].Version != row.Version {
		return database.ErrTurnRequestConflict
	}
	row.Version++
	q.memory[index] = *row
	return nil
}

func (q *promptQueue) claim(ctx context.Context, id string, turn *activeTurn) (database.TurnRequest, ChatRequest, error) {
	rows, err := q.pending(ctx)
	if err != nil {
		return database.TurnRequest{}, ChatRequest{}, err
	}
	for _, row := range rows {
		if id != "" && row.IdempotencyKey != "prompt:"+id {
			continue
		}
		if claimed(row) {
			return row, ChatRequest{}, database.ErrTurnRequestConflict
		}
		req, err := queuedRequest(row)
		if err != nil {
			return row, req, err
		}
		delivery := chat.Queue
		if turn != nil {
			delivery = chat.Steer
			deadline := chat.Deadline(time.Now(), row.ExpiresAt, delivery)
			row.ExpiresAt = &deadline
			if turn.execution != nil {
				tid, err := uuid.Parse(turn.execution.TurnID())
				if err != nil {
					return row, req, err
				}
				rid, err := uuid.Parse(turn.execution.PromptRunID())
				if err != nil {
					return row, req, err
				}
				row.TurnID = &tid
				row.PromptRunID = &rid
			}
		}
		err = q.change(ctx, &row, database.TurnRequestStatePending, delivery)
		return row, req, err
	}
	return database.TurnRequest{}, ChatRequest{}, database.ErrTurnRequestNotFound
}

func claimed(row database.TurnRequest) bool {
	value, _ := row.Response["claim"].(string)
	return value != ""
}

func (q *promptQueue) cancel(ctx context.Context, id string) error {
	rows, err := q.pending(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.IdempotencyKey == "prompt:"+id && !claimed(row) {
			return q.change(ctx, &row, database.TurnRequestStateCancelled, "")
		}
	}
	return database.ErrTurnRequestConflict
}

func (q *promptQueue) finish(ctx context.Context, row *database.TurnRequest, accepted bool) error {
	if accepted {
		return q.change(ctx, row, database.TurnRequestStateDelivered, "")
	}
	row.TurnID = nil
	row.PromptRunID = nil
	if !time.Now().Before(*row.ExpiresAt) {
		return q.change(ctx, row, database.TurnRequestStateExpired, "")
	}
	return q.change(ctx, row, database.TurnRequestStatePending, "")
}
