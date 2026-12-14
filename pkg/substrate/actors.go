// Moves an environment's actor between running and its snapshots, for a caller that keeps an
// environment alive between runs: suspending it to durable storage before its worker goes away,
// resuming it, reverting a crashed one to its last durable snapshot, and pinning where it resumes.
package substrate

import (
	"context"
	"fmt"
	"maps"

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

// PinToNode narrows the worker pools the actor of environment id resumes on to those whose labels
// match labels, from its next resume on. An actor whose external volumes live on one node is pinned
// to that node's pool, such as {"gavel.dev/node": actor.AssignedNode} after its first resume.
func (c *Client) PinToNode(ctx context.Context, id string, labels map[string]string) error {
	if len(labels) == 0 {
		return fmt.Errorf("pin substrate environment %s/%s: name the labels of the worker pools it may resume on", c.options.Atespace, id)
	}
	// UpdateActor needs the stored actor's UID and version as its precondition.
	actor, err := c.control.GetActor(ctx, &ateapipb.GetActorRequest{Actor: c.actorRef(id)})
	if err != nil {
		return fmt.Errorf("pin substrate environment %s/%s: %w", c.options.Atespace, id, err)
	}
	actor.WorkerSelector = &ateapipb.Selector{MatchLabels: maps.Clone(labels)}
	if _, err := c.control.UpdateActor(ctx, &ateapipb.UpdateActorRequest{Actor: actor}); err != nil {
		return fmt.Errorf("pin substrate environment %s/%s to worker pools labelled %v: %w", c.options.Atespace, id, labels, err)
	}
	return nil
}

func (c *Client) actorRef(id string) *ateapipb.ObjectRef {
	return &ateapipb.ObjectRef{Atespace: c.options.Atespace, Name: id}
}
