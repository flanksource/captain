package monitor

import (
	"bytes"
	"encoding/json"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/state"
)

// framedMessageIDs are the captain inbox message ids framed in the ingested
// messages' text: proof the agent's transcript holds them, so they were read.
func framedMessageIDs(messages []database.IngestMessage) []string {
	var ids []string
	for _, m := range messages {
		if !bytes.Contains(m.PartsJSON, []byte("captain-message")) {
			continue
		}
		var parts any
		if err := json.Unmarshal(m.PartsJSON, &parts); err != nil {
			continue
		}
		walkStrings(parts, func(text string) { ids = append(ids, hook.MessageIDs(text)...) })
	}
	return ids
}

func walkStrings(v any, visit func(string)) {
	switch value := v.(type) {
	case string:
		visit(value)
	case []any:
		for _, item := range value {
			walkStrings(item, visit)
		}
	case map[string]any:
		for _, item := range value {
			walkStrings(item, visit)
		}
	}
}

// recordReceipts marks read every captain inbox message the ingested transcript
// shows the agent received. A message another receipt already retired, or one
// sent to a different captain host, is not an error worth failing ingest for.
func (ing *ingestor) recordReceipts(providerSessionID string, messages []database.IngestMessage) {
	ids := framedMessageIDs(messages)
	if len(ids) == 0 || providerSessionID == "" {
		return
	}
	store, err := ing.monitor.sessionState()
	if err != nil {
		log.Warnf("recording message receipts for %s: %v", providerSessionID, err)
		return
	}
	for _, id := range ids {
		if err := store.MarkRead(providerSessionID, id); err != nil {
			log.Debugf("recording receipt of message %s for %s: %v", id, providerSessionID, err)
		}
	}
}

func (m *Monitor) sessionState() (state.Store, error) {
	if m.cfg.SessionStateDir != "" {
		return state.Store{Dir: m.cfg.SessionStateDir}, nil
	}
	dir, err := state.DefaultDir()
	return state.Store{Dir: dir}, err
}
