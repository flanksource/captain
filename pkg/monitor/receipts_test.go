package monitor

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ingestMessage(t *testing.T, parts any) database.IngestMessage {
	t.Helper()
	data, err := json.Marshal(parts)
	require.NoError(t, err)
	return database.IngestMessage{PartsJSON: data}
}

func TestFramedMessageIDsFindsFramesAnywhereInParts(t *testing.T) {
	framed := hook.FormatMessages([]state.Message{{ID: "0001", From: "gavel", Text: "fix it"}})
	messages := []database.IngestMessage{
		ingestMessage(t, []map[string]any{{"type": "text", "text": "plain user text"}}),
		ingestMessage(t, []map[string]any{{"type": "text", "text": "before " + framed}}),
		ingestMessage(t, []map[string]any{{"type": "tool_result", "content": []any{map[string]any{"text": hook.FormatMessages([]state.Message{{ID: "0002", From: "c", Text: "x"}})}}}}),
	}
	assert.Equal(t, []string{"0001", "0002"}, framedMessageIDs(messages))
}

func TestRecordReceiptsMarksFramedMessagesRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "session")
	store := state.Store{Dir: dir}
	const session = "1949a75e-5bf6-4ece-b053-e569d76fccd9"
	sent, err := store.Enqueue(session, state.Message{From: "gavel", Text: "fix it"})
	require.NoError(t, err)
	_, _, err = store.Claim(session, sent.ID, state.ChannelClaudeSocket)
	require.NoError(t, err)
	unseen, err := store.Enqueue(session, state.Message{From: "gavel", Text: "later"})
	require.NoError(t, err)

	ing := &ingestor{monitor: &Monitor{cfg: Config{SessionStateDir: dir}}}
	ing.recordReceipts(session, []database.IngestMessage{
		ingestMessage(t, []map[string]any{{"type": "text", "text": hook.FormatMessages([]state.Message{sent})}}),
	})

	messages, err := store.Messages(session)
	require.NoError(t, err)
	states := map[string]state.MessageState{}
	for _, m := range messages {
		states[m.ID] = m.State
	}
	assert.Equal(t, map[string]state.MessageState{sent.ID: state.MessageRead, unseen.ID: state.MessageQueued}, states)
}
