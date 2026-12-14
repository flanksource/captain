package cli

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/database"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	rpchttp "github.com/flanksource/clicky/rpc/http"
)

const (
	cachedListDefaultLimit = 100
	cachedListMaxLimit     = 500
)

// cachedSessionRecords serves a session list page from the serve cache when
// the cache holds every row the page needs: the window covers the request's
// activity range, or the page fills before reaching the window's edge. ok is
// false when the database must answer. The page, cursor and total are the
// ones the database query returns for the same request.
func cachedSessionRecords(ctx context.Context, db *database.DB, q sessionRecordQuery) (page sessionRecordPage, ok bool, err error) {
	cache := SessionCacheFromContext(ctx)
	if cache == nil || q.Limit < 0 || q.Limit > cachedListMaxLimit {
		return sessionRecordPage{}, false, nil
	}
	stop := rpchttp.Track(ctx, "cache")
	defer stop()
	limit := q.Limit
	if limit == 0 {
		limit = cachedListDefaultLimit
	}
	cursorAt, cursorID, hasCursor, err := database.DecodeSessionListCursor(q.Cursor)
	if err != nil {
		return sessionRecordPage{}, false, err
	}
	match, err := sessionRowMatcher(q)
	if err != nil {
		return sessionRecordPage{}, false, err
	}
	rows, warm, err := cache.Rows(ctx, match)
	if err != nil || !warm {
		return sessionRecordPage{}, false, err
	}
	after := rows
	if hasCursor {
		position := database.SessionCacheRow{SessionListSummary: database.SessionListSummary{ID: cursorID}, Activity: cursorAt}
		after = rows[:0:0]
		for _, row := range rows {
			if sessioncache.CompareListOrder(position, row) < 0 {
				after = append(after, row)
			}
		}
	}
	start := cache.WindowStart()
	inWindow := q.ActivityFrom != nil && !q.ActivityFrom.Before(start)
	if !inWindow && len(after) <= limit {
		return sessionRecordPage{}, false, nil
	}
	shown := after[:min(limit, len(after))]
	page = sessionRecordPage{Records: make([]SessionRecord, len(shown)), Total: len(rows)}
	for i, row := range shown {
		page.Records[i] = recordFromOverview(overviewFromSummary(row.SessionListSummary))
	}
	if len(after) > limit {
		last := shown[len(shown)-1]
		if page.NextCursor, err = database.EncodeSessionListCursor(last.Activity, last.ID); err != nil {
			return sessionRecordPage{}, false, err
		}
	}
	if !inWindow {
		older, err := db.CountSessionSummaries(ctx, olderThanWindow(q, start))
		if err != nil {
			return sessionRecordPage{}, false, err
		}
		page.Total += int(older)
	}
	return page, true, nil
}

// olderThanWindow is the database filter for the rows of q the cache window
// does not cover.
func olderThanWindow(q sessionRecordQuery, start time.Time) database.SessionListFilter {
	before := start
	if q.ActivityBefore != nil && q.ActivityBefore.Before(start) {
		before = *q.ActivityBefore
	}
	filter := database.SessionListFilter{
		ProjectRoot: q.ProjectRoot, Query: q.Query, RootsOnly: true, LiveOnly: q.LiveOnly,
		ActivityFrom: q.ActivityFrom, ActivityBefore: &before,
	}
	if q.Source != "" && q.Source != "all" {
		filter.Source = q.Source
	}
	return filter
}

// sessionRowMatcher is the session list query's WHERE clause over a cached
// row (see database.sessionListMatches): rows are cached only for roots and
// only when not excluded by model, and their search text and liveness come
// from that query's own SQL.
func sessionRowMatcher(q sessionRecordQuery) (func(database.SessionCacheRow) bool, error) {
	source := ""
	if q.Source != "" && q.Source != "all" {
		source = strings.TrimSpace(q.Source)
	}
	root := strings.TrimRight(strings.TrimSpace(q.ProjectRoot), "/")
	var search *regexp.Regexp
	if query := strings.TrimSpace(q.Query); query != "" {
		var err error
		if search, err = ilikeContains(query); err != nil {
			return nil, err
		}
	}
	return func(row database.SessionCacheRow) bool {
		switch {
		case source != "" && row.Source != source:
			return false
		case root != "" && (row.CWD == nil || (*row.CWD != root && !strings.HasPrefix(*row.CWD, root+"/"))):
			return false
		case q.LiveOnly && !row.Live:
			return false
		case q.ActivityFrom != nil && row.Activity.Before(*q.ActivityFrom):
			return false
		case q.ActivityBefore != nil && !row.Activity.Before(*q.ActivityBefore):
			return false
		case search != nil && !search.MatchString(row.SearchText):
			return false
		}
		return true
	}, nil
}

// ilikeContains compiles PostgreSQL's `text ILIKE '%' || query || '%'`: in
// query, % matches any run of characters, _ any one character, and a
// backslash makes the next character literal.
func ilikeContains(query string) (*regexp.Regexp, error) {
	var pattern strings.Builder
	pattern.WriteString(`(?is)`)
	escaped := false
	for _, r := range query {
		switch {
		case escaped:
			pattern.WriteString(regexp.QuoteMeta(string(r)))
			escaped = false
		case r == '\\':
			escaped = true
		case r == '%':
			pattern.WriteString(`.*`)
		case r == '_':
			pattern.WriteString(`.`)
		default:
			pattern.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	return regexp.Compile(pattern.String())
}
