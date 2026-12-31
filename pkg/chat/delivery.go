// Package chat owns follow-up delivery for live provider sessions.
package chat

import (
	"context"
	"errors"
	"time"

	"github.com/flanksource/captain/pkg/api"
)

const (
	Queue  = "queue"
	Steer  = "steer"
	Cancel = "cancel"
)

type Capabilities struct {
	Interrupt bool `json:"interrupt"`
	Steer     bool `json:"steer"`
	FollowUp  bool `json:"followUp"`
	Resume    bool `json:"resume"`
	// SetPermissionMode reports that the live run can switch permission posture
	// mid-session.
	SetPermissionMode bool `json:"setPermissionMode"`
	// SetModel reports that the live run can switch model mid-session.
	SetModel bool `json:"setModel"`
}

type Message struct {
	MessageID string     `json:"messageId"`
	Text      string     `json:"text"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

func (m Message) Expired(now time.Time) bool { return m.ExpiresAt != nil && !now.Before(*m.ExpiresAt) }

func Deadline(now time.Time, requested *time.Time, delivery string) time.Time {
	limit := now.Add(30 * time.Minute)
	if delivery == Steer {
		limit = now.Add(time.Minute)
	}
	if requested != nil && (delivery != Steer || requested.Before(limit)) {
		return *requested
	}
	return limit
}

type Steering struct {
	Provider  api.Provider
	Input     api.Spec
	ExpiresAt time.Time
}

func (s Steering) Send(ctx context.Context) error {
	provider, ok := api.ProviderAs[api.SteerableProvider](s.Provider)
	if !ok {
		return errors.New("active provider cannot be steered")
	}
	ctx, cancel := context.WithDeadline(ctx, s.ExpiresAt)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return provider.Steer(ctx, s.Input)
}
