package deliver

import (
	"context"
	"fmt"

	"github.com/flanksource/captain/pkg/session/amp"
)

// deliverToAmp sends text to the Amp thread named by the target's session id.
// An Amp thread runs in its orb, not on this host, so it has no captain-hook
// state or inbox: Amp's API is its only channel.
func (d Deliverer) deliverToAmp(ctx context.Context, target Target, text string) (Result, error) {
	if target.SessionID == "" {
		return Result{}, fmt.Errorf("%w: amp session has no thread id", ErrNoChannel)
	}
	if err := d.sendAmpThread(ctx, target.SessionID, text); err != nil {
		return Result{}, err
	}
	return Result{Channel: ChannelAmpThread, Status: StatusQueued}, nil
}

// sendAmpThread posts text to one of the token owner's Amp orb threads. Amp
// queues it behind a running turn. A failed or unconfirmed post is not
// retried, since Amp's API has no idempotency key.
func (d Deliverer) sendAmpThread(ctx context.Context, threadID, text string) error {
	client := d.Amp
	if client == nil {
		token, err := amp.ResolveToken()
		if err != nil {
			return err
		}
		client = amp.New(token.Token)
	}
	_, err := client.Send(ctx, threadID, text)
	return err
}
