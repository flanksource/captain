package deliver

import (
	"context"

	"github.com/flanksource/captain/pkg/session/amp"
)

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
