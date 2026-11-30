// Moves an environment's actor between running and its snapshots, for a caller that keeps an
// environment alive between runs: suspending it to durable storage before its worker goes away,
// resuming it, and reverting a crashed one to its last durable snapshot.
package substrate

import (
	"context"
	"fmt"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
)

// Suspend checkpoints the actor of environment id and returns once its snapshot is in durable
// storage, so it survives its worker going away: substrate kills an actor still running on a worker
// that is shutting down, losing everything since its last durable snapshot. A suspended actor is
// left as it is.
func (c *Client) Suspend(ctx context.Context, id string) error {
	if _, err := c.control.SuspendActor(ctx, &ateapipb.SuspendActorRequest{
		Actor:   c.actorRef(id),
		Options: &ateapipb.SuspendOptions{Mode: ateapipb.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS},
	}); err != nil {
		return fmt.Errorf("suspend substrate environment %s/%s: %w", c.options.Atespace, id, err)
	}
	return nil
}

// Resume resumes the actor of environment id from its latest snapshot, on a worker substrate
// places it on.
func (c *Client) Resume(ctx context.Context, id string) error {
	if _, err := c.control.ResumeActor(ctx, &ateapipb.ResumeActorRequest{Actor: c.actorRef(id)}); err != nil {
		return fmt.Errorf("resume substrate environment %s/%s: %w", c.options.Atespace, id, err)
	}
	return nil
}

// Revert returns the actor of environment id to suspended at its durable snapshot, as a crashed
// actor must be before it can resume. What it did since that snapshot is lost.
func (c *Client) Revert(ctx context.Context, id string) error {
	if _, err := c.control.RevertActor(ctx, &ateapipb.RevertActorRequest{Actor: c.actorRef(id)}); err != nil {
		return fmt.Errorf("revert substrate environment %s/%s to its durable snapshot: %w", c.options.Atespace, id, err)
	}
	return nil
}

func (c *Client) actorRef(id string) *ateapipb.ObjectRef {
	return &ateapipb.ObjectRef{Atespace: c.options.Atespace, Name: id}
}
