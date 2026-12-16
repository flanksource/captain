package aichat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
	"github.com/google/uuid"
)

func (s *Service) drainPrompts(ctx context.Context, id string) {
	store, err := s.threads(ctx)
	if err != nil {
		serviceLog.Errorf("open prompt queue: %v", err)
		return
	}
	q := s.prompts(store, id)
	q.mu.Lock()
	if q.draining {
		q.wake = true
		q.mu.Unlock()
		return
	}
	q.draining = true
	q.failure = ""
	q.mu.Unlock()
	go func() {
		for {
			success, err := s.deliverNext(ctx, q)
			if err != nil || !success {
				q.mu.Lock()
				if q.wake {
					q.wake = false
					q.mu.Unlock()
					continue
				}
				q.draining = false
				if err != nil {
					q.failure = err.Error()
					serviceLog.Errorf("deliver queued prompt: %v", err)
				}
				q.mu.Unlock()
				return
			}
		}
	}()
}

func (s *Service) deliverNext(ctx context.Context, q *promptQueue) (bool, error) {
	q.mu.Lock()
	if err := q.repair(ctx); err != nil {
		q.mu.Unlock()
		return false, err
	}
	row, req, err := q.claim(ctx, "", nil)
	q.mu.Unlock()
	if errors.Is(err, database.ErrTurnRequestNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	accepted := false
	out := &chatOutcome{expiresAt: row.ExpiresAt, alreadyRecorded: row.Request["alreadyRecorded"] == true, onAccepted: func(msg UIMessage) error {
		accepted = true
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.accept(ctx, &row, msg)
	}}
	err = s.executeChat(ctx, req, nil, out)
	if !accepted {
		q.mu.Lock()
		releaseErr := q.release(ctx, &row)
		q.mu.Unlock()
		if releaseErr == nil && row.State == database.TurnRequestStateExpired {
			return true, nil
		}
		err = errors.Join(err, releaseErr)
	}
	return out.success, err
}

func (t *activeTurn) steerable() bool {
	if t == nil || !t.ready.Load() || t.awaitingReceipt.Load() || !t.accepting() {
		return false
	}
	_, ok := api.ProviderAs[api.SteerableProvider](t.provider)
	return ok
}

func (s *Service) steerPrompt(ctx context.Context, q *promptQueue, turn *activeTurn, input messageInput) error {
	if !turn.steerable() || input.ExpectedTurnID != turn.id {
		return fmt.Errorf("%w: turn no longer steerable", database.ErrTurnRequestConflict)
	}
	turn.delivery.Lock()
	defer turn.delivery.Unlock()
	if !turn.steerable() {
		return database.ErrTurnRequestConflict
	}
	q.mu.Lock()
	row, req, err := q.claim(ctx, input.MessageID, turn)
	q.mu.Unlock()
	if err != nil {
		return err
	}
	msg := req.Messages[0]
	if q.db == nil || turn.execution != nil {
		msg.TurnID = turn.id
	}
	spec, err := s.steeringInput(turn.steering, req)
	if err == nil {
		deadline := chat.Deadline(time.Now(), input.ExpiresAt, chat.Steer)
		if deadline.After(*row.ExpiresAt) {
			deadline = *row.ExpiresAt
		}
		err = (chat.Steering{Provider: turn.provider, Input: spec, ExpiresAt: deadline}).Send(turn.steering)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.Join(database.ErrTurnRequestConflict, err, q.change(ctx, &row, database.TurnRequestStateExpired))
		}
		if turn.steering.Err() != nil || errors.Is(err, api.ErrNoActiveTurn) {
			return errors.Join(database.ErrTurnRequestConflict, err, q.change(ctx, &row, database.TurnRequestStateCancelled))
		}
		return errors.Join(err, q.release(ctx, &row))
	}
	// Provider acceptance is irreversible. Never requeue on a persistence failure.
	return q.accept(ctx, &row, msg)
}

func (q *promptQueue) accept(ctx context.Context, row *database.TurnRequest, msg UIMessage) error {
	if q.db != nil && msg.TurnID != "" {
		id, err := uuid.Parse(msg.TurnID)
		if err != nil {
			return errors.Join(err, q.change(ctx, row, database.TurnRequestStateCancelled))
		}
		row.TurnID = &id
	} else if msg.TurnID != "" {
		row.Response = map[string]any{"turnId": msg.TurnID}
	}
	if err := q.change(ctx, row, database.PromptAccepted); err != nil {
		return err
	}
	return q.record(ctx, row, msg)
}

func (q *promptQueue) repair(ctx context.Context) error {
	rows, err := q.pending(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.State != database.PromptAccepted {
			continue
		}
		req, err := queuedRequest(row)
		if err != nil {
			return err
		}
		msg := req.Messages[0]
		if row.TurnID != nil {
			msg.TurnID = row.TurnID.String()
		} else if turnID, ok := row.Response["turnId"].(string); ok {
			msg.TurnID = turnID
		}
		if err := q.record(ctx, &row, msg); err != nil {
			return err
		}
	}
	return nil
}

func (q *promptQueue) record(ctx context.Context, row *database.TurnRequest, msg UIMessage) error {
	req, err := queuedRequest(*row)
	if err != nil {
		return err
	}
	if q.db == nil {
		if err := q.store.AppendMessage(ctx, req.ThreadID, msg); err != nil {
			return err
		}
		return q.change(ctx, row, database.TurnRequestStateDelivered)
	}
	return q.db.Transaction(ctx, func(tx *database.DB) error {
		row.State = database.TurnRequestStateDelivered
		if err := tx.ChangePrompt(ctx, *row); err != nil {
			return err
		}
		if row.Request["alreadyRecorded"] == true {
			return nil
		}
		return (&DatabaseThreadStore{db: tx}).AppendMessage(ctx, req.ThreadID, msg)
	})
}

func (s *Service) steeringInput(ctx context.Context, req ChatRequest) (api.Spec, error) {
	attachments, err := s.resolveAttachments(ctx, req.Messages)
	if err != nil {
		return api.Spec{}, err
	}
	messages, err := canonicalMessages(req, attachments)
	if err != nil {
		return api.Spec{}, err
	}
	text, refs, err := agentPrompt(messages, true)
	if err != nil {
		return api.Spec{}, err
	}
	extra, err := requestSystem("", req)
	if err != nil {
		return api.Spec{}, err
	}
	if extra != "" {
		text += "\n\n" + extra
	}
	return api.Spec{Prompt: api.Prompt{User: text, Attachments: refs}}, nil
}
