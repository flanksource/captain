package cli

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/state"
)

// mergeHookState attaches captain-hook's state file to a session detail when
// one exists for its provider session id. A session with no sampled process
// row is marked live only when the state file's PID still runs with the
// recorded start time, so a dead or reused PID never reads as live.
func mergeHookState(detail *session.Session, store state.Store) error {
	if detail.ProviderSessionID == "" {
		return nil
	}
	current, err := store.Load(detail.ProviderSessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("session %s state file: %w", detail.ProviderSessionID, err)
	}
	path, err := store.Path(detail.ProviderSessionID)
	if err != nil {
		return err
	}
	messages, err := store.Messages(detail.ProviderSessionID)
	if err != nil {
		return fmt.Errorf("session %s inbox: %w", detail.ProviderSessionID, err)
	}
	hook := &session.LiveHook{
		StateFile: path,
		Alive:     current.Process != nil && current.EndedAt == nil && state.Live(*current.Process),
		Socket:    current.Messaging != nil && current.Messaging.Socket != "",
		Waiter:    current.Waiter, Surface: current.Surface, Turns: current.Turns,
		Stats: current.Stats, Lineage: current.Lineage, Launch: current.PromptSpec,
		Metadata: current.Metadata, UpdatedAt: current.UpdatedAt, EndedAt: current.EndedAt,
	}
	hook.WaiterArmed = hook.Alive && current.Waiter.Armed(time.Now())
	if current.Process != nil {
		hook.PID = current.Process.PID
		hook.ProcessStartedAt = &current.Process.StartedAt
	}
	for _, message := range messages {
		if hook.Inbox == nil {
			hook.Inbox = map[state.MessageState]int{}
		}
		hook.Inbox[message.State]++
	}
	detail.Hook = hook
	if detail.Live == nil && hook.Alive {
		detail.Live = &session.LiveProcess{
			PID: hook.PID, Status: "running", Active: true, StartedAt: hook.ProcessStartedAt, CWD: current.CWD,
		}
	}
	return nil
}
