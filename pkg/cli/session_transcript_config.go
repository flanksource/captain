package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	sessionquery "github.com/flanksource/captain/pkg/session/query"
	"github.com/flanksource/clicky/cache/ordered"
	"github.com/flanksource/commons-db/query"
	"github.com/flanksource/commons-db/recordstore"
	"github.com/flanksource/commons-db/recordstore/ndjson"
	"github.com/flanksource/commons-db/recordstore/sqlite"
)

const (
	transcriptSourceEnv   = "CAPTAIN_TRANSCRIPT_SOURCE"
	transcriptPathEnv     = "CAPTAIN_TRANSCRIPT_PATH"
	transcriptLookbackEnv = "CAPTAIN_TRANSCRIPT_LOOKBACK"
	sessionTranscriptKind = "session_transcript"
)

// OpenSessionTranscript reads server transcript configuration from the environment.
func OpenSessionTranscript() (*sessionquery.TranscriptOptions, io.Closer, error) {
	source := strings.TrimSpace(os.Getenv(transcriptSourceEnv))
	path := strings.TrimSpace(os.Getenv(transcriptPathEnv))
	lookback, err := sessionTranscriptLookback()
	if err != nil {
		return nil, nil, err
	}
	if source == "" || source == "native" {
		if path != "" {
			return nil, nil, fmt.Errorf("%s requires %s=sqlite or ndjson", transcriptPathEnv, transcriptSourceEnv)
		}
		if lookback == 0 {
			return nil, nil, nil
		}
		return &sessionquery.TranscriptOptions{Lookback: lookback}, nil, nil
	}
	var store recordstore.PageReadCloser
	switch source {
	case "sqlite":
		store, err = sqlite.OpenPageReader(sqlite.PageReaderOptions{Path: path, Schema: sessionTranscriptSchema})
	case "ndjson":
		store, err = ndjson.OpenPageReader(ndjson.PageReaderOptions{Dir: path})
	default:
		return nil, nil, fmt.Errorf("%s must be native, sqlite or ndjson, got %q", transcriptSourceEnv, source)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open %s session transcript at %s: %w", source, path, err)
	}
	reader, err := sessionquery.TranscriptRecordSource(store)
	if err != nil {
		return nil, nil, errors.Join(err, store.Close())
	}
	return &sessionquery.TranscriptOptions{Source: reader, Lookback: lookback}, store, nil
}

func sessionTranscriptLookback() (int, error) {
	raw := strings.TrimSpace(os.Getenv(transcriptLookbackEnv))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > ordered.MaxPageSize {
		return 0, fmt.Errorf("%s must be between 1 and %d", transcriptLookbackEnv, ordered.MaxPageSize)
	}
	return value, nil
}

func sessionTranscriptSchema(kind string) (recordstore.KindSchema, error) {
	if kind != sessionTranscriptKind {
		return recordstore.KindSchema{}, fmt.Errorf("unexpected session transcript recordstore kind %q", kind)
	}
	return recordstore.KindSchema{
		Kind: kind,
		Columns: []query.ColumnDef{
			{Name: "id", Type: query.ColumnTypeString},
			{Name: "role", Type: query.ColumnTypeString},
			{Name: "parts", Type: query.ColumnTypeJSON},
			{Name: "turnId", Type: query.ColumnTypeString},
			{Name: "provenance", Type: query.ColumnTypeJSON},
			{Name: "sourceLine", Type: query.ColumnTypeNumber},
			{Name: "placeholder", Type: query.ColumnTypeBoolean},
		},
		Options: recordstore.KindOptions{Key: "id", OnConflict: recordstore.OnConflictReplace},
	}, nil
}

func sessionTranscriptMiddleware(next http.Handler, options *sessionquery.TranscriptOptions) http.Handler {
	if options == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if activeDatabaseContextName(r.Context()) == defaultDatabaseContextName {
			r = r.WithContext(sessionquery.WithTranscriptOptions(r.Context(), options))
		}
		next.ServeHTTP(w, r)
	})
}
