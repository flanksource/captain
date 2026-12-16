package aichat

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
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
	row, req, err := q.claim(ctx, "", nil)
	q.mu.Unlock()
	if errors.Is(err, database.ErrTurnRequestNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	admitted := false
	out := &chatOutcome{onAdmit: func() error {
		admitted = true
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.finish(ctx, &row, true)
	}}
	err = s.executeChat(ctx, req, nil, out)
	if !admitted {
		q.mu.Lock()
		err = errors.Join(err, q.finish(ctx, &row, false))
		q.mu.Unlock()
	}
	return out.success, err
}

func (t *activeTurn) steerable() bool {
	if t == nil || !t.ready.Load() || t.steering.Err() != nil {
		return false
	}
	_, ok := api.ProviderAs[api.SteerableProvider](t.provider)
	return ok
}

func (s *Service) steerPrompt(ctx context.Context, store ThreadStore, q *promptQueue, turn *activeTurn, input messageInput) error {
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
	msg.TurnID = turn.id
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
			return errors.Join(database.ErrTurnRequestConflict, err, q.change(ctx, &row, database.TurnRequestStateExpired, ""))
		}
		if turn.steering.Err() != nil || errors.Is(err, api.ErrNoActiveTurn) {
			return errors.Join(database.ErrTurnRequestConflict, err, q.change(ctx, &row, database.TurnRequestStateCancelled, ""))
		}
		return errors.Join(err, q.finish(ctx, &row, false))
	}
	// Provider acceptance is irreversible. Never requeue on a persistence failure.
	return errors.Join(q.finish(ctx, &row, true), store.AppendMessage(ctx, req.ThreadID, msg))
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
