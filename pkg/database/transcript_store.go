package database

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/objectstore"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Session transcripts live in the transcript object store, not in Postgres.
// Each session's messages are an append-only log of zstd-compressed JSONL
// chunks under sessions/<session-id>/<generation>/. A later record for the same
// sequence replaces the earlier one when the log is folded, so edits, converged
// re-ingests and replaced chat messages are appends too. When a generation
// collects maxTranscriptChunks chunks, the folded state is rewritten as a new
// generation of one chunk and the old one is queued for deletion.
//
// captain_session_transcripts is the pointer: the current generation, its chunk
// names, and the facts other tables and hosts query without reading the
// transcript. Every write locks that row, so concurrent writers of one session
// append in turn and none of their chunks is lost.
//
// Sessions written before transcripts moved keep their messages in the legacy
// captain_messages table until their first write here, which moves them into
// the store, or until `captain sessions migrate-transcripts` does.

const maxTranscriptChunks = 32

// transcriptRecord is one message as stored in a chunk.
type transcriptRecord struct {
	ID                uuid.UUID       `json:"id"`
	TurnID            *uuid.UUID      `json:"turnId,omitempty"`
	ProviderMessageID *string         `json:"providerMessageId,omitempty"`
	Sequence          int64           `json:"sequence"`
	Role              string          `json:"role"`
	Parts             json.RawMessage `json:"parts"`
	Raw               json.RawMessage `json:"raw,omitempty"`
	SourceLine        *int64          `json:"sourceLine,omitempty"`
	OccurredAt        *time.Time      `json:"occurredAt,omitempty"`
	RecordedAt        time.Time       `json:"recordedAt"`
}

// sameContent reports whether two records would read back identically.
func (r transcriptRecord) sameContent(other transcriptRecord) bool {
	return r.Role == other.Role && bytes.Equal(r.Parts, other.Parts) && bytes.Equal(r.Raw, other.Raw) &&
		equalPtr(r.TurnID, other.TurnID) && equalPtr(r.ProviderMessageID, other.ProviderMessageID) &&
		equalPtr(r.SourceLine, other.SourceLine) && equalTime(r.OccurredAt, other.OccurredAt)
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// transcriptState is one session's folded transcript.
type transcriptState struct {
	bySequence map[int64]transcriptRecord
	byProvider map[string]int64
}

func newTranscriptState() *transcriptState {
	return &transcriptState{bySequence: map[int64]transcriptRecord{}, byProvider: map[string]int64{}}
}

func (s *transcriptState) clone() *transcriptState {
	out := &transcriptState{
		bySequence: make(map[int64]transcriptRecord, len(s.bySequence)),
		byProvider: make(map[string]int64, len(s.byProvider)),
	}
	for k, v := range s.bySequence {
		out.bySequence[k] = v
	}
	for k, v := range s.byProvider {
		out.byProvider[k] = v
	}
	return out
}

func (s *transcriptState) apply(record transcriptRecord) {
	if previous, ok := s.bySequence[record.Sequence]; ok && previous.ProviderMessageID != nil {
		delete(s.byProvider, *previous.ProviderMessageID)
	}
	s.bySequence[record.Sequence] = record
	if record.ProviderMessageID != nil {
		s.byProvider[*record.ProviderMessageID] = record.Sequence
	}
}

func (s *transcriptState) byProviderID(id string) (transcriptRecord, bool) {
	sequence, ok := s.byProvider[id]
	if !ok {
		return transcriptRecord{}, false
	}
	record, ok := s.bySequence[sequence]
	return record, ok
}

// ordered is every record by sequence.
func (s *transcriptState) ordered() []transcriptRecord {
	out := make([]transcriptRecord, 0, len(s.bySequence))
	for _, record := range s.bySequence {
		out = append(out, record)
	}
	slices.SortFunc(out, func(a, b transcriptRecord) int { return compareInt(a.Sequence, b.Sequence) })
	return out
}

func compareInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// sessionTranscriptRecord is the captain_session_transcripts pointer row.
type sessionTranscriptRecord struct {
	SessionID     uuid.UUID       `gorm:"column:session_id;type:uuid;primaryKey"`
	Generation    string          `gorm:"column:generation"`
	Chunks        []string        `gorm:"column:chunks;serializer:json;type:jsonb"`
	MessageCount  int64           `gorm:"column:message_count"`
	ToolCallCount int64           `gorm:"column:tool_call_count"`
	StoredBytes   int64           `gorm:"column:stored_bytes"`
	LastMessageAt *time.Time      `gorm:"column:last_message_at"`
	AskState      json.RawMessage `gorm:"column:ask_state;type:jsonb"`
	UpdatedAt     time.Time       `gorm:"column:updated_at"`
}

func (sessionTranscriptRecord) TableName() string { return "captain_session_transcripts" }

func transcriptPrefix(sessionID uuid.UUID, generation string) string {
	return "sessions/" + sessionID.String() + "/" + generation + "/"
}

// transcriptCacheEntry is a folded state and the pointer it was folded from.
type transcriptCacheEntry struct {
	generation string
	chunks     []string
	state      *transcriptState
}

// transcriptStore is the object store plus a bounded cache of folded sessions,
// so a follower's re-read or a scroll back fetches only chunks it has not seen.
type transcriptStore struct {
	store objectstore.Store

	mu    sync.Mutex
	cache map[uuid.UUID]*transcriptCacheEntry
	order []uuid.UUID
}

const transcriptCacheSessions = 128

func newTranscriptStore(store objectstore.Store) *transcriptStore {
	return &transcriptStore{store: store, cache: map[uuid.UUID]*transcriptCacheEntry{}}
}

var defaultTranscripts struct {
	once  sync.Once
	mu    sync.Mutex
	store *transcriptStore
	err   error
}

// SetDefaultTranscriptStore replaces the process-wide transcript store every
// handle without WithTranscriptStore uses. Hosts call it at startup; tests call
// it with a store under a temporary directory.
func SetDefaultTranscriptStore(store objectstore.Store) {
	defaultTranscripts.once.Do(func() {})
	defaultTranscripts.mu.Lock()
	defer defaultTranscripts.mu.Unlock()
	defaultTranscripts.store, defaultTranscripts.err = newTranscriptStore(store), nil
}

// WithTranscriptStore selects the object store this handle keeps transcripts in.
func WithTranscriptStore(store objectstore.Store) Option {
	return func(options *openOptions) { options.transcripts = store }
}

func (db *DB) transcriptStore(ctx context.Context) (*transcriptStore, error) {
	if root := db.Root(); root.transcripts != nil {
		return root.transcripts, nil
	}
	defaultTranscripts.once.Do(func() {
		store, err := objectstore.OpenDefault(ctx)
		defaultTranscripts.mu.Lock()
		defer defaultTranscripts.mu.Unlock()
		if err != nil {
			defaultTranscripts.err = fmt.Errorf("open Captain transcript store: %w", err)
			return
		}
		defaultTranscripts.store = newTranscriptStore(store)
	})
	defaultTranscripts.mu.Lock()
	defer defaultTranscripts.mu.Unlock()
	return defaultTranscripts.store, defaultTranscripts.err
}

// load folds the transcript a pointer names, reading only the chunks the cache
// has not folded yet.
func (t *transcriptStore) load(ctx context.Context, row sessionTranscriptRecord) (*transcriptState, error) {
	t.mu.Lock()
	entry := t.cache[row.SessionID]
	t.mu.Unlock()
	state, from := newTranscriptState(), 0
	if entry != nil && entry.generation == row.Generation && len(entry.chunks) <= len(row.Chunks) &&
		slices.Equal(entry.chunks, row.Chunks[:len(entry.chunks)]) {
		if len(entry.chunks) == len(row.Chunks) {
			return entry.state, nil
		}
		state, from = entry.state.clone(), len(entry.chunks)
	}
	prefix := transcriptPrefix(row.SessionID, row.Generation)
	for _, name := range row.Chunks[from:] {
		data, err := t.store.Get(ctx, prefix+name)
		if err != nil {
			return nil, fmt.Errorf("read transcript chunk %s%s: %w", prefix, name, err)
		}
		records, err := decodeTranscriptChunk(data)
		if err != nil {
			return nil, fmt.Errorf("decode transcript chunk %s%s: %w", prefix, name, err)
		}
		for _, record := range records {
			state.apply(record)
		}
	}
	t.remember(row, state)
	return state, nil
}

func (t *transcriptStore) remember(row sessionTranscriptRecord, state *transcriptState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.cache[row.SessionID]; !ok {
		t.order = append(t.order, row.SessionID)
		if len(t.order) > transcriptCacheSessions {
			delete(t.cache, t.order[0])
			t.order = t.order[1:]
		}
	}
	t.cache[row.SessionID] = &transcriptCacheEntry{
		generation: row.Generation, chunks: slices.Clone(row.Chunks), state: state,
	}
}

var (
	zstdEncoder, _ = zstd.NewWriter(nil)
	zstdDecoder, _ = zstd.NewReader(nil)
)

func encodeTranscriptChunk(records []transcriptRecord) ([]byte, error) {
	var buffer bytes.Buffer
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			return nil, fmt.Errorf("encode transcript message %d: %w", record.Sequence, err)
		}
		buffer.Write(line)
		buffer.WriteByte('\n')
	}
	return zstdEncoder.EncodeAll(buffer.Bytes(), nil), nil
}

func decodeTranscriptChunk(data []byte) ([]transcriptRecord, error) {
	plain, err := zstdDecoder.DecodeAll(data, nil)
	if err != nil {
		return nil, err
	}
	var records []transcriptRecord
	scanner := bufio.NewScanner(bytes.NewReader(plain))
	scanner.Buffer(make([]byte, 0, 1<<20), len(plain)+1)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var record transcriptRecord
		if err := json.Unmarshal(line, &record); err != nil {
			return nil, err
		}
		records = append(records, record)
	}
	return records, scanner.Err()
}

// transcriptMutation edits a session's folded transcript and returns the
// records it wrote; an empty result leaves the transcript as it was.
type transcriptMutation func(state *transcriptState, now time.Time) ([]transcriptRecord, error)

// updateTranscript runs mutate against the session's transcript under its
// pointer row lock and appends what changed as one chunk. The chunk is written
// before the pointer moves, so a failure leaves at most an unreferenced chunk,
// never a pointer to a missing one.
func (db *DB) updateTranscript(ctx context.Context, sessionID uuid.UUID, mutate transcriptMutation) error {
	if err := db.requireGorm(); err != nil {
		return err
	}
	store, err := db.transcriptStore(ctx)
	if err != nil {
		return err
	}
	var committed *sessionTranscriptRecord
	var committedState *transcriptState
	err = db.Transaction(ctx, func(tx *DB) error {
		row, err := tx.lockTranscript(ctx, sessionID)
		if err != nil {
			return err
		}
		seeding := row.Generation == ""
		var state *transcriptState
		if seeding {
			if state, err = tx.legacyTranscriptState(ctx, sessionID); err != nil {
				return err
			}
		} else {
			loaded, err := store.load(ctx, row)
			if err != nil {
				return err
			}
			state = loaded.clone()
		}
		now := time.Now().UTC()
		written, err := mutate(state, now)
		if err != nil {
			return err
		}
		if len(written) == 0 && (!seeding || len(state.bySequence) == 0) {
			return nil
		}
		next := row
		chunk := written
		if seeding || len(row.Chunks) >= maxTranscriptChunks {
			next.Generation, next.Chunks, next.StoredBytes = newTranscriptName(now), nil, 0
			chunk = state.ordered()
		}
		data, err := encodeTranscriptChunk(chunk)
		if err != nil {
			return err
		}
		name := newTranscriptName(now) + ".jsonl.zst"
		if err := store.store.Put(ctx, transcriptPrefix(sessionID, next.Generation)+name, data); err != nil {
			return fmt.Errorf("write transcript chunk for session %s: %w", sessionID, err)
		}
		next.Chunks = append(slices.Clone(next.Chunks), name)
		next.StoredBytes += int64(len(data))
		if err := tx.saveTranscriptPointer(ctx, next, state, now); err != nil {
			return err
		}
		if seeding {
			if err := tx.gorm.WithContext(ctx).Exec(`DELETE FROM captain_messages WHERE session_id = ?`, sessionID).Error; err != nil {
				return fmt.Errorf("move legacy messages of session %s: %w", sessionID, err)
			}
		} else if next.Generation != row.Generation {
			if err := tx.queueTranscriptGarbage(ctx, transcriptPrefix(sessionID, row.Generation)); err != nil {
				return err
			}
		}
		committed, committedState = &next, state
		return nil
	})
	if err != nil {
		return err
	}
	if committed != nil {
		store.remember(*committed, committedState)
	}
	return nil
}

// newTranscriptName sorts by creation time and never repeats.
func newTranscriptName(now time.Time) string {
	return now.UTC().Format("20060102T150405.000000000Z") + "-" + uuid.NewString()[:8]
}

func (db *DB) lockTranscript(ctx context.Context, sessionID uuid.UUID) (sessionTranscriptRecord, error) {
	if err := db.gorm.WithContext(ctx).Exec(
		`INSERT INTO captain_session_transcripts (session_id) VALUES (?) ON CONFLICT (session_id) DO NOTHING`, sessionID,
	).Error; err != nil {
		if strings.Contains(err.Error(), "captain_session_transcripts_session_id_fkey") {
			return sessionTranscriptRecord{}, fmt.Errorf("%w: %s", ErrSessionNotFound, sessionID)
		}
		return sessionTranscriptRecord{}, fmt.Errorf("create transcript pointer for session %s: %w", sessionID, err)
	}
	var row sessionTranscriptRecord
	if err := db.gorm.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).
		First(&row, "session_id = ?", sessionID).Error; err != nil {
		return sessionTranscriptRecord{}, fmt.Errorf("lock transcript pointer for session %s: %w", sessionID, err)
	}
	return row, nil
}

func (db *DB) saveTranscriptPointer(ctx context.Context, row sessionTranscriptRecord, state *transcriptState, now time.Time) error {
	records := state.ordered()
	var tools int64
	var last *time.Time
	for _, record := range records {
		tools += int64(countToolParts(record.Parts))
		if record.OccurredAt != nil && (last == nil || record.OccurredAt.After(*last)) {
			at := *record.OccurredAt
			last = &at
		}
	}
	ask, err := json.Marshal(transcriptAskStateOf(records))
	if err != nil {
		return fmt.Errorf("encode transcript ask state: %w", err)
	}
	var askArg any
	if string(ask) != "null" {
		askArg = string(ask)
	}
	chunks, err := json.Marshal(row.Chunks)
	if err != nil {
		return err
	}
	if err := db.gorm.WithContext(ctx).Exec(`UPDATE captain_session_transcripts SET
		generation = ?, chunks = ?::jsonb, message_count = ?, tool_call_count = ?, stored_bytes = ?,
		last_message_at = ?, ask_state = ?::jsonb, updated_at = ?
		WHERE session_id = ?`,
		row.Generation, string(chunks), len(records), tools, row.StoredBytes, last, askArg, now, row.SessionID,
	).Error; err != nil {
		return fmt.Errorf("move transcript pointer for session %s: %w", row.SessionID, err)
	}
	return nil
}

func (db *DB) queueTranscriptGarbage(ctx context.Context, prefix string) error {
	if err := db.gorm.WithContext(ctx).Exec(
		`INSERT INTO captain_transcript_garbage (prefix) VALUES (?) ON CONFLICT (prefix) DO NOTHING`, prefix,
	).Error; err != nil {
		return fmt.Errorf("queue transcript objects %s for deletion: %w", prefix, err)
	}
	return nil
}

// legacyMessageRow is a captain_messages row, read only to move it.
type legacyMessageRow struct {
	ID                uuid.UUID  `gorm:"column:id"`
	TurnID            *uuid.UUID `gorm:"column:turn_id"`
	ProviderMessageID *string    `gorm:"column:provider_message_id"`
	Sequence          int64      `gorm:"column:sequence"`
	Role              string     `gorm:"column:role"`
	Parts             []byte     `gorm:"column:parts"`
	Raw               []byte     `gorm:"column:raw"`
	SourceLine        *int64     `gorm:"column:source_line"`
	OccurredAt        *time.Time `gorm:"column:occurred_at"`
	RecordedAt        time.Time  `gorm:"column:recorded_at"`
}

func (db *DB) legacyTranscriptState(ctx context.Context, sessionID uuid.UUID) (*transcriptState, error) {
	var rows []legacyMessageRow
	if err := db.gorm.WithContext(ctx).Table("captain_messages").
		Select("id, turn_id, provider_message_id, sequence, role, parts, raw, source_line, occurred_at, recorded_at").
		Where("session_id = ?", sessionID).Order("sequence").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read legacy messages of session %s: %w", sessionID, err)
	}
	state := newTranscriptState()
	for _, row := range rows {
		state.apply(transcriptRecord{
			ID: row.ID, TurnID: row.TurnID, ProviderMessageID: row.ProviderMessageID, Sequence: row.Sequence,
			Role: row.Role, Parts: compactJSON(row.Parts), Raw: compactJSON(row.Raw), SourceLine: row.SourceLine,
			OccurredAt: row.OccurredAt, RecordedAt: row.RecordedAt.UTC(),
		})
	}
	return state, nil
}

// compactJSON normalizes a document so equal content compares equal bytewise.
func compactJSON(document []byte) json.RawMessage {
	document = bytes.TrimSpace(document)
	if len(document) == 0 {
		return nil
	}
	var out bytes.Buffer
	if err := json.Compact(&out, document); err != nil {
		return append(json.RawMessage(nil), document...)
	}
	return out.Bytes()
}

// countToolParts is the overview's tool-call predicate: a part typed
// dynamic-tool or tool-* that names its tool.
func countToolParts(parts json.RawMessage) int {
	var decoded []struct {
		Type     string `json:"type"`
		ToolName string `json:"toolName"`
	}
	if json.Unmarshal(parts, &decoded) != nil {
		return 0
	}
	count := 0
	for _, part := range decoded {
		if (part.Type == "dynamic-tool" || strings.HasPrefix(part.Type, "tool-")) && part.ToolName != "" {
			count++
		}
	}
	return count
}

// TranscriptPointer is where a session's transcript is and what it holds.
type TranscriptPointer struct {
	SessionID     uuid.UUID  `json:"sessionId"`
	Generation    string     `json:"generation"`
	Chunks        []string   `json:"chunks"`
	MessageCount  int64      `json:"messageCount"`
	ToolCallCount int64      `json:"toolCallCount"`
	StoredBytes   int64      `json:"storedBytes"`
	LastMessageAt *time.Time `json:"lastMessageAt,omitempty"`
}

// transcriptPointers returns the stored pointers of sessions whose transcript
// lives in the store; sessions absent from the map still read legacy rows.
func (db *DB) transcriptPointers(ctx context.Context, sessionIDs []uuid.UUID) (map[uuid.UUID]sessionTranscriptRecord, error) {
	out := map[uuid.UUID]sessionTranscriptRecord{}
	if len(sessionIDs) == 0 {
		return out, nil
	}
	var rows []sessionTranscriptRecord
	if err := db.gorm.WithContext(ctx).Where("session_id IN ? AND generation <> ''", sessionIDs).Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("read transcript pointers: %w", err)
	}
	for _, row := range rows {
		out[row.SessionID] = row
	}
	return out, nil
}

// storedTranscriptMessages reads the messages of the sessions whose pointers
// are given, as transcript rows.
func (db *DB) storedTranscriptMessages(ctx context.Context, pointers map[uuid.UUID]sessionTranscriptRecord) ([]TranscriptMessage, error) {
	if len(pointers) == 0 {
		return nil, nil
	}
	store, err := db.transcriptStore(ctx)
	if err != nil {
		return nil, err
	}
	var out []TranscriptMessage
	for _, pointer := range pointers {
		state, err := store.load(ctx, pointer)
		if err != nil {
			return nil, err
		}
		for _, record := range state.ordered() {
			out = append(out, TranscriptMessage{
				ID: record.ID, SessionID: pointer.SessionID, TurnID: record.TurnID,
				ProviderMessageID: record.ProviderMessageID, Sequence: record.Sequence, Role: record.Role,
				Parts: record.Parts, SourceLine: record.SourceLine, OccurredAt: record.OccurredAt,
			})
		}
	}
	return out, nil
}

// orderTranscript sorts one session's messages the way they happened: on their
// own occurred_at or, for an untimed line, the latest timestamp of a provider
// line (positive sequence) before it, nulls first, sequence breaking ties.
func orderTranscript(rows []TranscriptMessage) {
	slices.SortFunc(rows, func(a, b TranscriptMessage) int { return compareInt(a.Sequence, b.Sequence) })
	effective := make(map[int64]*time.Time, len(rows))
	var carried *time.Time
	for _, row := range rows {
		at := row.OccurredAt
		if at == nil {
			at = carried
		}
		effective[row.Sequence] = at
		if row.Sequence > 0 && row.OccurredAt != nil && (carried == nil || row.OccurredAt.After(*carried)) {
			carried = row.OccurredAt
		}
	}
	slices.SortStableFunc(rows, func(a, b TranscriptMessage) int {
		ta, tb := effective[a.Sequence], effective[b.Sequence]
		switch {
		case ta == nil && tb != nil:
			return -1
		case ta != nil && tb == nil:
			return 1
		case ta != nil && tb != nil && !ta.Equal(*tb):
			return ta.Compare(*tb)
		}
		return compareInt(a.Sequence, b.Sequence)
	})
}

// GetTranscriptPointer returns where a session's transcript is stored, or nil
// when it still lives in the legacy captain_messages rows.
func (db *DB) GetTranscriptPointer(ctx context.Context, sessionID uuid.UUID) (*TranscriptPointer, error) {
	pointers, err := db.transcriptPointers(ctx, []uuid.UUID{sessionID})
	if err != nil {
		return nil, err
	}
	row, ok := pointers[sessionID]
	if !ok {
		return nil, nil
	}
	return &TranscriptPointer{
		SessionID: row.SessionID, Generation: row.Generation, Chunks: row.Chunks, MessageCount: row.MessageCount,
		ToolCallCount: row.ToolCallCount, StoredBytes: row.StoredBytes, LastMessageAt: row.LastMessageAt,
	}, nil
}

// SweepTranscriptGarbage deletes the object prefixes queued at least olderThan
// ago (deleted sessions, replaced generations) and returns how many it removed.
// The delay lets a reader that resolved the old pointer finish reading it.
func (db *DB) SweepTranscriptGarbage(ctx context.Context, olderThan time.Duration) (int, error) {
	if err := db.requireGorm(); err != nil {
		return 0, err
	}
	store, err := db.transcriptStore(ctx)
	if err != nil {
		return 0, err
	}
	var prefixes []string
	if err := db.gorm.WithContext(ctx).Table("captain_transcript_garbage").
		Where("created_at < ?", time.Now().Add(-olderThan)).Order("created_at").Limit(1000).
		Pluck("prefix", &prefixes).Error; err != nil {
		return 0, fmt.Errorf("list transcript garbage: %w", err)
	}
	removed := 0
	for _, prefix := range prefixes {
		if err := store.store.DeletePrefix(ctx, prefix); err != nil {
			return removed, err
		}
		if err := db.gorm.WithContext(ctx).Exec(`DELETE FROM captain_transcript_garbage WHERE prefix = ?`, prefix).Error; err != nil {
			return removed, fmt.Errorf("forget transcript garbage %s: %w", prefix, err)
		}
		removed++
	}
	return removed, nil
}

// MoveLegacyTranscript moves one session's captain_messages rows into the
// transcript store. It reports false when the session had nothing to move.
func (db *DB) MoveLegacyTranscript(ctx context.Context, sessionID uuid.UUID) (bool, error) {
	moved := false
	err := db.updateTranscript(ctx, sessionID, func(state *transcriptState, _ time.Time) ([]transcriptRecord, error) {
		moved = len(state.bySequence) > 0
		return nil, nil
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return moved, err
}

// ListLegacyTranscriptSessions returns up to limit sessions that still keep
// messages in captain_messages.
func (db *DB) ListLegacyTranscriptSessions(ctx context.Context, limit int) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	if err := db.gorm.WithContext(ctx).Raw(
		`SELECT DISTINCT session_id FROM captain_messages LIMIT ?`, limit,
	).Scan(&ids).Error; err != nil {
		return nil, fmt.Errorf("list sessions with legacy messages: %w", err)
	}
	return ids, nil
}

// TruncateLegacyMessages empties captain_messages once no row remains to move,
// returning its disk space at once. It refuses while any session still keeps
// messages there.
func (db *DB) TruncateLegacyMessages(ctx context.Context) error {
	return db.Transaction(ctx, func(tx *DB) error {
		if err := tx.gorm.WithContext(ctx).Exec(`LOCK TABLE captain_messages IN ACCESS EXCLUSIVE MODE`).Error; err != nil {
			return fmt.Errorf("lock captain_messages: %w", err)
		}
		var remaining int64
		if err := tx.gorm.WithContext(ctx).Raw(`SELECT count(*) FROM captain_messages`).Scan(&remaining).Error; err != nil {
			return fmt.Errorf("count captain_messages: %w", err)
		}
		if remaining > 0 {
			return fmt.Errorf("captain_messages still holds %d messages; move them before truncating", remaining)
		}
		if err := tx.gorm.WithContext(ctx).Exec(`TRUNCATE captain_messages`).Error; err != nil {
			return fmt.Errorf("truncate captain_messages: %w", err)
		}
		return nil
	})
}

// TranscriptStoreURL names the object store this handle keeps transcripts in.
func (db *DB) TranscriptStoreURL(ctx context.Context) (string, error) {
	store, err := db.transcriptStore(ctx)
	if err != nil {
		return "", err
	}
	return store.store.URL(), nil
}
