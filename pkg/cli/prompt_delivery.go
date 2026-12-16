package cli

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
)

func (c *chatSession) changeQueued(ctx context.Context, req ChatMessageRequest) (ChatMessageResponse, error) {
	c.mu.Lock()
	idx := slices.IndexFunc(c.queue, func(m ChatQueuedMessage) bool { return m.MessageID == req.MessageID })
	if idx < 0 || c.terminal || c.queue[idx].Expired(time.Now()) {
		c.mu.Unlock()
		return ChatMessageResponse{}, newChatError(409, "prompt is no longer queued")
	}
	msg := c.queue[idx]
	response := ChatMessageResponse{RunID: c.runID, MessageID: msg.MessageID, Status: "cancelled", Capabilities: c.state.Capabilities}
	var deliveryErr error
	if req.Delivery == chat.Steer {
		if c.state.Status != "running" || !c.state.Capabilities.Steer || req.ExpectedTurnID == "" || req.ExpectedTurnID != c.state.TurnID || c.turnContext == nil {
			c.mu.Unlock()
			return ChatMessageResponse{}, newChatError(409, "turn no longer steerable")
		}
		provider, turnCtx := c.provider, c.turnContext
		c.mu.Unlock()
		target, cancel := context.WithCancel(turnCtx)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		until := chat.Deadline(time.Now(), msg.ExpiresAt, chat.Steer)
		if req.ExpiresAt != nil && req.ExpiresAt.Before(until) {
			until = *req.ExpiresAt
		}
		steering := chat.Steering{Provider: provider, Input: c.followUpRequest(c.rendered.Input, msg.Text), ExpiresAt: until}
		if err := steering.Send(target); err != nil {
			if turnCtx.Err() == nil && !errors.Is(err, api.ErrNoActiveTurn) && !errors.Is(err, context.DeadlineExceeded) {
				return ChatMessageResponse{}, err
			}
			deliveryErr = newChatError(409, "steering expired or turn ended")
		} else {
			response.Status = "steered"
		}
		c.mu.Lock()
	}
	c.queue = slices.DeleteFunc(c.queue, func(m ChatQueuedMessage) bool { return m.MessageID == msg.MessageID })
	c.state.Queued = slices.Clone(c.queue)
	state := c.stateCopyLocked()
	c.mu.Unlock()
	if response.Status == "steered" && msg.ExpiresAt != nil {
		c.publishUser(msg)
	}
	c.stream.setChatState(state)
	return response, deliveryErr
}
