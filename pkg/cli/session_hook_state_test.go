package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMergeHookState(t *testing.T) {
	const (
		providerID = "1949a75e-hooked"
		token      = "secret-messaging-token"
	)
	store := state.Store{Dir: t.TempDir()}
	self, err := state.CurrentProcess(os.Getpid())
	require.NoError(t, err)
	armed := time.Now().UTC().Truncate(time.Second)
	gavel := json.RawMessage(`{"thread":"e7d54364"}`)
	write := func(t *testing.T, process state.Process, ended bool) {
		t.Helper()
		_, err := store.Update(providerID, func(s *state.State) error {
			s.CWD = "/work/repo"
			s.Process = &process
			s.Messaging = &state.Messaging{Socket: "/tmp/claude.sock", Token: token}
			s.Surface = &state.Surface{SurfaceID: "206ECDA4", WorkspaceID: "ws-1"}
			s.Waiter = &state.Waiter{PID: process.PID, ArmedAt: armed, ExpiresAt: armed.Add(24 * time.Hour)}
			s.Turns = &state.Turns{Count: 3, LastEvent: "Stop"}
			s.Lineage = &state.Lineage{ParentSessionID: "parent-1"}
			s.Metadata = map[string]json.RawMessage{"gavel": gavel}
			s.EndedAt = nil
			if ended {
				now := time.Now().UTC()
				s.EndedAt = &now
			}
			return nil
		})
		require.NoError(t, err)
	}

	t.Run("leaves the detail alone without a state file", func(t *testing.T) {
		detail := &session.Session{ProviderSessionID: "no-state-file"}
		require.NoError(t, mergeHookState(detail, store))
		assert.Nil(t, detail.Hook)
		assert.Nil(t, detail.Live)
	})

	t.Run("marks a session live from its state file and never exposes the token", func(t *testing.T) {
		write(t, self, false)
		_, err := store.Enqueue(providerID, state.Message{From: "gavel", Text: "ping"})
		require.NoError(t, err)
		detail := &session.Session{ProviderSessionID: providerID}

		require.NoError(t, mergeHookState(detail, store))

		require.NotNil(t, detail.Live)
		assert.Equal(t, session.LiveProcess{PID: self.PID, Status: "running", Active: true, StartedAt: &self.StartedAt, CWD: "/work/repo"}, *detail.Live)
		require.NotNil(t, detail.Hook)
		path, err := store.Path(providerID)
		require.NoError(t, err)
		assert.Equal(t, path, detail.Hook.StateFile)
		assert.True(t, detail.Hook.Alive)
		assert.True(t, detail.Hook.Socket)
		assert.True(t, detail.Hook.WaiterArmed)
		assert.Equal(t, "206ECDA4", detail.Hook.Surface.SurfaceID)
		assert.Equal(t, 3, detail.Hook.Turns.Count)
		assert.Equal(t, "parent-1", detail.Hook.Lineage.ParentSessionID)
		assert.JSONEq(t, string(gavel), string(detail.Hook.Metadata["gavel"]))
		assert.Equal(t, map[state.MessageState]int{state.MessageQueued: 1}, detail.Hook.Inbox)
		encoded, err := json.Marshal(detail)
		require.NoError(t, err)
		assert.NotContains(t, string(encoded), token)
	})

	t.Run("keeps the sampled process and only attaches the hook state", func(t *testing.T) {
		sampled := &session.LiveProcess{PID: self.PID, Status: "sleeping", Active: true, CPUPercent: 4.5, Command: "claude"}
		detail := &session.Session{ProviderSessionID: providerID, Live: sampled}
		require.NoError(t, mergeHookState(detail, store))
		assert.Same(t, sampled, detail.Live)
		assert.Equal(t, session.LiveProcess{PID: self.PID, Status: "sleeping", Active: true, CPUPercent: 4.5, Command: "claude"}, *detail.Live)
		assert.NotNil(t, detail.Hook)
	})

	t.Run("does not mark an ended session live, but still shows its state", func(t *testing.T) {
		write(t, self, true)
		detail := &session.Session{ProviderSessionID: providerID}
		require.NoError(t, mergeHookState(detail, store))
		assert.Nil(t, detail.Live)
		require.NotNil(t, detail.Hook)
		assert.False(t, detail.Hook.Alive)
		assert.False(t, detail.Hook.WaiterArmed)
		assert.NotNil(t, detail.Hook.EndedAt)
	})

	t.Run("does not mark a reused PID live", func(t *testing.T) {
		write(t, state.Process{PID: self.PID, StartedAt: self.StartedAt.Add(-time.Hour)}, false)
		detail := &session.Session{ProviderSessionID: providerID}
		require.NoError(t, mergeHookState(detail, store))
		assert.Nil(t, detail.Live)
		assert.False(t, detail.Hook.Alive)
	})

	t.Run("fails loudly on a corrupt state file", func(t *testing.T) {
		path, err := store.Path(providerID)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
		err = mergeHookState(&session.Session{ProviderSessionID: providerID}, store)
		require.ErrorContains(t, err, filepath.Base(path))
	})
}
