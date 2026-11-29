package deliver

import (
	"context"

	"github.com/flanksource/captain/pkg/session/amp"
)

// sendAmpThread posts text to an Amp Orb thread the token's account owns.
// Amp accepts the message into the thread's queue; a failed or unconfirmed
// post is not retried, since Amp's API has no idempotency key.
func (d Deliverer) sendAmpThread(ctx context.Context, threadID, text string) error {
	client := d.Amp
	if client == nil {
		token, err := amp.ResolveToken()
		if err != nil {
			return err
		}
		client = amp.New(token.Token)
	}
	if _, err := client.OwnedOrb(ctx, threadID); err != nil {
		return err
	}
	_, err := client.Send(ctx, threadID, text)
	return err
}
