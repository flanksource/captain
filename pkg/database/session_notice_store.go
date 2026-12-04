package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session"
	"github.com/google/uuid"
)

// noticeRole is the transcript role lifecycle notices are written under, so a
// reader can tell "the harness committed this" from anything the model said.
const noticeRole = "system"

// roleForNotice keeps a notice's own kind in the transcript. A verify verdict is
// the run's outcome rather than narration of it, so it is selectable by role —
// "which runs failed verification, and on what" is a query, not a text search.
func roleForNotice(notice api.Notice) string {
	switch notice.Kind {
	case api.EventVerified:
		return session.RoleVerified
	case api.EventVerifyFailed:
		return session.RoleVerifyFailed
	default:
		return noticeRole
	}
}

// PutSessionNotices records what a run's lifecycle hooks did as transcript
// messages, so a commit cut between two turns is readable from the transcript
// rather than only from whatever scrolled past in the terminal.
//
// Sequences are negative, counting down from the lowest already present. The
// positive space belongs to the transcript ingester, which keys every message on
// its line number in the provider's JSONL (see monitor.transcriptSequence) and
// converges on (session_id, sequence): a notice written at MAX(sequence)+1 —
// what PutChatMessage would give it — is the line number the file is about to
// grow into, so the next ingest pass would overwrite the notice with that line's
// real content and nobody would see either loss. No JSONL line is ever numbered
// below 1, so the negative half of the space is ours alone.
//
// Ordering is therefore carried by OccurredAt, not by sequence; the transcript
// reads sort on it first.
func (db *DB) PutSessionNotices(ctx context.Context, sessionID uuid.UUID, notices []api.Notice) error {
	if err := db.requireGorm(); err != nil {
		return err
	}
	if sessionID == uuid.Nil {
		return fmt.Errorf("%w: session ID is required", ErrInvalidSession)
	}
	records := make([]transcriptRecord, 0, len(notices))
	for i, notice := range notices {
		text := strings.TrimSpace(notice.Text)
		if text == "" {
			continue
		}
		content, err := noticeParts(notice, text)
		if err != nil {
			return fmt.Errorf("encode notice %d: %w", i, err)
		}
		parts, err := json.Marshal(content)
		if err != nil {
			return fmt.Errorf("encode notice %d: %w", i, err)
		}
		at := notice.At
		if at.IsZero() {
			at = time.Now().UTC()
		}
		records = append(records, transcriptRecord{
			Role: roleForNotice(notice), Parts: parts, OccurredAt: &at,
			// Stable across replays of the same run, so re-flushing the same
			// workspace (a resumed run, a retried write) updates rather than
			// duplicates.
			ProviderMessageID: noticeMessageID(sessionID, notice, i),
		})
	}
	if len(records) == 0 {
		return nil
	}
	err := db.updateTranscript(ctx, sessionID, func(state *transcriptState, now time.Time) ([]transcriptRecord, error) {
		var floor int64
		for sequence := range state.bySequence {
			floor = min(floor, sequence)
		}
		var written []transcriptRecord
		for i, record := range records {
			// A replayed flush must not stack duplicates, so the provider
			// message ID decides: a known notice keeps its sequence.
			if previous, ok := state.byProviderID(*record.ProviderMessageID); ok {
				existing := previous
				existing.Role, existing.Parts, existing.OccurredAt = record.Role, record.Parts, record.OccurredAt
				if existing.sameContent(previous) {
					continue
				}
				state.apply(existing)
				written = append(written, existing)
				continue
			}
			record.ID, record.RecordedAt, record.Sequence = uuid.New(), now, floor-int64(i+1)
			state.apply(record)
			written = append(written, record)
		}
		return written, nil
	})
	if err != nil {
		return fmt.Errorf("write %d Captain session notice(s): %w", len(records), err)
	}
	return nil
}

// noticeParts is the notice as transcript content: its prose, and — for a
// verdict — the typed report beside it under the AI SDK's data-part convention,
// exactly as the live stream carries the two.
//
// Storing only the text made a stored verdict strictly poorer than a live one: a
// reader got "failed in 4ms — verify:go test" and nothing else, while the tree,
// the checklist and the counters the verification panel is built to draw had all
// been thrown away at the point they were written down.
func noticeParts(notice api.Notice, text string) ([]session.Part, error) {
	parts := []session.Part{{Type: session.PartText, Text: text}}
	if notice.Report == nil {
		return parts, nil
	}
	encoded, err := json.Marshal(notice.Report)
	if err != nil {
		return nil, fmt.Errorf("encode the verify report of %q: %w", notice.Report.Name, err)
	}
	return append(parts, session.Part{Type: session.PartVerify, Data: encoded}), nil
}

// noticeMessageID identifies a notice across replays of the same run. The phase
// and text alone are not unique — a run commits at PhaseTurn repeatedly with the
// same wording — so the index within the flush disambiguates.
func noticeMessageID(sessionID uuid.UUID, notice api.Notice, index int) *string {
	id := fmt.Sprintf("notice-%s-%d-%d", sessionID, notice.At.UTC().UnixNano(), index)
	return &id
}
