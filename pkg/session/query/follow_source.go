package query

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/google/uuid"
)

type followSource struct {
	follower       *follower
	root           uuid.UUID
	generation     string
	providerPath   string
	providerFormat string
	external       ordered.Source[session.Message]
	file           []ordered.Record[session.Message]
	fileVersions   map[string]string
	versions       map[uuid.UUID]map[uuid.UUID]string
}

func (s *followSource) prepare(ctx context.Context, thread followThread, sub *sessionSubscription) ([]ordered.Record[session.Message], error) {
	f := s.follower
	if s.external != nil {
		sub.follow(thread.sessionIDs(nil))
		return nil, nil
	}
	messages, err := f.providerMessages(thread)
	if err != nil {
		return nil, err
	}
	changedOwners, full := sub.changedSessions()
	if s.root != thread.source.ID || s.providerPath != "" {
		s.versions = nil
	}
	s.root = thread.source.ID
	s.file = nil
	if len(messages) > 0 {
		s.providerPath, s.providerFormat = f.tail.path, f.tail.source
		sub.follow(thread.sessionIDs(nil))
		return s.prepareFile(messages)
	}
	s.providerPath, s.providerFormat = "", ""
	s.generation = "postgres:" + s.root.String()
	return s.preparePostgres(ctx, thread, sub, changedOwners, full)
}

func (s *followSource) prepareFile(messages []session.Message) ([]ordered.Record[session.Message], error) {
	s.generation = "file:" + s.providerPath
	versions := make(map[string]string, len(messages))
	var updates []ordered.Record[session.Message]
	for i, message := range messages {
		if message.ID == "" {
			return nil, fmt.Errorf("follow Captain session %s: %s message at line %d has no ID", s.follower.identity, message.Role, message.SourceLine)
		}
		data, err := json.Marshal(message)
		if err != nil {
			return nil, fmt.Errorf("fingerprint Captain message %s: %w", message.ID, err)
		}
		version := fmt.Sprintf("%x", sha256.Sum256(data))
		record := ordered.Record[session.Message]{Cursor: ordered.Cursor{Order: int64(i), ID: message.ID}, Revision: version, Value: message}
		s.file = append(s.file, record)
		versions[message.ID] = version
		if s.fileVersions != nil && s.fileVersions[message.ID] != version {
			updates = append(updates, record)
		}
	}
	s.fileVersions = versions
	if len(updates) > ordered.MaxPageSize {
		return nil, ErrTranscriptCursorExpired
	}
	return updates, nil
}

func (s *followSource) preparePostgres(ctx context.Context, thread followThread, sub *sessionSubscription, changedOwners []string, full bool) ([]ordered.Record[session.Message], error) {
	primed := s.versions != nil
	ids := thread.sessionIDs(nil)
	if !primed || full {
		changedOwners = nil
	} else {
		for _, id := range ids {
			if _, known := s.versions[uuid.MustParse(id)]; !known {
				changedOwners = append(changedOwners, id)
			}
		}
		if len(changedOwners) == 0 {
			return nil, nil
		}
	}
	rows, err := s.follower.db.ThreadMessageRevisions(ctx, s.root, changedOwners)
	if err != nil {
		return nil, err
	}
	versions, changed := projectThreadRevisions(s.versions, rows, changedOwners, ids)
	for id := range versions {
		ids = append(ids, id.String())
	}
	sub.follow(ids)
	s.versions = versions
	if len(changed) == 0 {
		return nil, nil
	}
	if len(changed) > ordered.MaxPageSize {
		return nil, ErrTranscriptCursorExpired
	}
	updates, err := s.follower.db.ReadChangedThreadMessages(ctx, s.root, changed)
	if err != nil {
		return nil, err
	}
	return s.postgresRecords(ctx, updates)
}

func projectThreadRevisions(previous map[uuid.UUID]map[uuid.UUID]string, rows []database.ThreadMessageRevision, changedOwners, knownOwners []string) (map[uuid.UUID]map[uuid.UUID]string, []uuid.UUID) {
	versions := make(map[uuid.UUID]map[uuid.UUID]string, len(knownOwners))
	if len(changedOwners) > 0 {
		for id, owner := range previous {
			versions[id] = owner
		}
	}
	for _, id := range changedOwners {
		versions[uuid.MustParse(id)] = nil
	}
	for _, id := range knownOwners {
		owner := uuid.MustParse(id)
		if _, ok := versions[owner]; !ok {
			versions[owner] = nil
		}
	}
	var changed []uuid.UUID
	for _, row := range rows {
		if versions[row.SessionID] == nil {
			versions[row.SessionID] = make(map[uuid.UUID]string)
		}
		versions[row.SessionID][row.ID] = row.Version
		if previous != nil && previous[row.SessionID][row.ID] != row.Version {
			changed = append(changed, row.ID)
		}
	}
	return versions, changed
}

func (s *followSource) Read(ctx context.Context, req ordered.ReadRequest) (ordered.Page[session.Message], error) {
	if s.external != nil {
		return s.external.Read(ctx, req)
	}
	page := ordered.Page[session.Message]{Generation: s.generation}
	if s.file != nil {
		page.Rows = transcriptRecordWindow(s.file, req)
		return page, nil
	}
	before, err := postgresMessagePosition(req.Before)
	if err != nil {
		return page, err
	}
	after, err := postgresMessagePosition(req.After)
	if err != nil {
		return page, err
	}
	rows, err := s.follower.db.ReadThreadTranscriptPage(ctx, database.ThreadTranscriptPage{
		RootID: s.root, Before: before, After: after, Newest: req.After == nil, Limit: req.Limit,
	})
	if err != nil {
		return page, err
	}
	page.Rows, err = s.postgresRecords(ctx, rows)
	return page, err
}

func (s *followSource) postgresRecords(ctx context.Context, rows []database.TranscriptMessage) ([]ordered.Record[session.Message], error) {
	messages, err := s.follower.projectRows(ctx, rows)
	if err != nil {
		return nil, err
	}
	records := make([]ordered.Record[session.Message], len(messages))
	for i := range messages {
		records[i] = ordered.Record[session.Message]{Cursor: postgresMessageCursor(rows[i], messages[i].ID), Value: messages[i]}
	}
	slices.SortFunc(records, func(a, b ordered.Record[session.Message]) int { return a.Cursor.Compare(b.Cursor) })
	return records, nil
}

func (s *followSource) messageByID(ctx context.Context, id string) (*session.Message, error) {
	if s.external != nil {
		row, err := findOrderedRecord(ctx, s.external, &ordered.ReadRequest{Partition: s.follower.identity}, id, nil)
		if err != nil || row == nil {
			return nil, err
		}
		return &row.Value, nil
	}
	if s.file != nil {
		for i := len(s.file) - 1; i >= 0; i-- {
			if s.file[i].Cursor.ID == id {
				return &s.file[i].Value, nil
			}
		}
		return nil, nil
	}
	row, err := s.follower.db.ReadThreadTranscriptMessage(ctx, s.root, id)
	if err != nil || row == nil {
		return nil, err
	}
	messages, err := s.follower.projectRows(ctx, []database.TranscriptMessage{*row})
	if err != nil {
		return nil, err
	}
	return &messages[0], nil
}

func transcriptRecordWindow(rows []ordered.Record[session.Message], req ordered.ReadRequest) []ordered.Record[session.Message] {
	if req.After != nil {
		index, equal := slices.BinarySearchFunc(rows, *req.After, compareTranscriptCursor)
		if equal {
			index++
		}
		return rows[index:min(len(rows), index+req.Limit)]
	}
	end := len(rows)
	if req.Before != nil {
		end, _ = slices.BinarySearchFunc(rows, *req.Before, compareTranscriptCursor)
	}
	return rows[max(0, end-req.Limit):end]
}

func compareTranscriptCursor(row ordered.Record[session.Message], cursor ordered.Cursor) int {
	return row.Cursor.Compare(cursor)
}

func handoverUpdates(previous, current []ordered.Record[session.Message]) []ordered.Record[session.Message] {
	old := make(map[string]session.Message, len(previous))
	for _, record := range previous {
		old[record.Cursor.ID] = record.Value
	}
	var updates []ordered.Record[session.Message]
	for _, record := range current {
		message, known := old[record.Cursor.ID]
		if !known || message.Role != record.Value.Role || !reflect.DeepEqual(message.Parts, record.Value.Parts) {
			updates = append(updates, record)
		}
	}
	return updates
}
