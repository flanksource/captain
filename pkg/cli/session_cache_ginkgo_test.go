package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/database"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	"github.com/flanksource/clicky/route"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// databaseOnly hides the *database.DB behind the list-store interface, so
// dbSessionRecords answers from the database even while a cache is set.
type databaseOnly struct{ db *database.DB }

func (d databaseOnly) ListSessionSummaries(ctx context.Context, f database.SessionListFilter) (database.SessionListPage, error) {
	return d.db.ListSessionSummaries(ctx, f)
}

// seededSession is one root session the cache specs list and read.
type seededSession struct {
	source, cwd, title string
	age                time.Duration
}

var _ = Describe("Session cache", Ordered, func() {
	var (
		db     *database.DB
		cache  *sessioncache.Service
		ids    []uuid.UUID
		now    = time.Now().UTC().Truncate(time.Microsecond)
		seeded = []seededSession{
			{"claude", "/work/captain", "fix cache warm-up", time.Hour},
			{"codex", "/work/captain/webapp", "render session list", 2 * time.Hour},
			{"claude", "/work/clicky", "write-back flush", 2 * time.Hour}, // ties the activity above
			{"codex", "/work/gavel", "lint 100% of files", 3 * 24 * time.Hour},
			{"claude", "/work/captainx", "sibling project, not a child path", 5 * 24 * time.Hour},
			{"codex", "/work/captain", "older than the window", 10 * 24 * time.Hour},
			{"claude", "/work/clicky", "much older than the window", 30 * 24 * time.Hour},
		}
	)

	BeforeAll(func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_session_cache"})
		var err error
		db, err = database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		setCaptainDBForTest(db)
		DeferCleanup(func() {
			setCaptainDBForTest(nil)
			Expect(db.Close()).To(Succeed())
		})
		for _, s := range seeded {
			row, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: uuid.NewString(), Source: s.source, Provider: "anthropic",
				HostID: captainHostID(), CWD: s.cwd, Title: s.title,
			})
			Expect(err).NotTo(HaveOccurred())
			at := now.Add(-s.age)
			Expect(db.Gorm().Exec("UPDATE captain_sessions SET started_at = ?, last_activity_at = ? WHERE id = ?",
				at, at, row.ID).Error).To(Succeed())
			ids = append(ids, row.ID)
		}
		child, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic", HostID: captainHostID(),
			ParentSessionID: &ids[0], ParentRelation: database.SessionParentRelationAgent, Title: "a subagent",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(child.ID).NotTo(BeZero())

		cache, err = sessioncache.New(ctx, sessioncache.Options{
			DB: db, ComposeView: composeSessionViewByID(db), ViewRefreshAfter: -1,
			OnError: func(err error) { GinkgoWriter.Printf("session cache: %v\n", err) },
		})
		Expect(err).NotTo(HaveOccurred())
		followCtx, stop := context.WithCancel(context.Background())
		followed := make(chan error, 1)
		go func() { followed <- cache.Follow(followCtx) }()
		DeferCleanup(func() {
			stop()
			Eventually(followed).Should(Receive())
			Expect(cache.Close(context.Background())).To(Succeed())
		})
		Eventually(cache.Warmed).Should(BeTrue())
	})

	Describe("list parity", func() {
		It("preserves dashboard activity timestamps and isolates cached readers", func(ctx SpecContext) {
			filter := database.SessionListFilter{RootsOnly: true, Limit: 2}
			first, err := cache.ListSessionSummaries(ctx, filter)
			Expect(err).NotTo(HaveOccurred())
			Expect(first.Rows).To(HaveLen(2))
			first.Rows[0].ActivityAt = time.Time{}
			again, err := cache.ListSessionSummaries(ctx, filter)
			Expect(err).NotTo(HaveOccurred())
			Expect(again.Rows[0].ActivityAt).To(BeTemporally("==", now.Add(-time.Hour)))
		})
		windowFrom := func() *time.Time { at := now.Add(-6 * 24 * time.Hour); return &at }
		olderFrom := func() *time.Time { at := now.Add(-20 * 24 * time.Hour); return &at }

		// pages walks every page of q through dbSessionRecords against list.
		pages := func(ctx context.Context, list sessionListStore, q sessionRecordQuery) []sessionRecordPage {
			var out []sessionRecordPage
			for range 20 {
				page, err := dbSessionRecords(ctx, list, q)
				Expect(err).NotTo(HaveOccurred())
				out = append(out, page)
				if page.NextCursor == "" {
					return out
				}
				q.Cursor = page.NextCursor
			}
			Fail("pagination did not end")
			return nil
		}

		DescribeTable("serves the pages, cursors and totals the database query returns",
			func(spec SpecContext, q sessionRecordQuery, servedFromCache bool) {
				ctx := WithSessionCache(spec, cache)
				_, cached, err := cachedSessionRecords(ctx, db, q)
				Expect(err).NotTo(HaveOccurred())
				Expect(cached).To(Equal(servedFromCache))
				Expect(pages(ctx, db, q)).To(Equal(pages(ctx, databaseOnly{db}, q)))
			},
			Entry("every root, two per page", sessionRecordQuery{Limit: 2}, true),
			Entry("one source", sessionRecordQuery{Source: "codex", Limit: 1}, true),
			Entry("a project and its subdirectories, not a sibling prefix",
				sessionRecordQuery{ProjectRoot: "/work/captain/", Limit: 1}, true),
			Entry("a title search", sessionRecordQuery{Query: "FLUSH"}, false),
			Entry("a LIKE wildcard in the search", sessionRecordQuery{Query: "lint 1_0"}, false),
			Entry("an escaped percent in the search", sessionRecordQuery{Query: `100\%`}, false),
			Entry("live sessions only", sessionRecordQuery{LiveOnly: true}, false),
			Entry("a range inside the window", sessionRecordQuery{ActivityFrom: windowFrom(), Limit: 2}, true),
			Entry("a range reaching past the window", sessionRecordQuery{ActivityFrom: olderFrom(), Limit: 1}, true),
		)

		It("lists a session created after warm-up once its change is applied", func(spec SpecContext) {
			ctx := WithSessionCache(spec, cache)
			created, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic",
				HostID: captainHostID(), CWD: "/work/new", Title: "created after warm-up",
			})
			Expect(err).NotTo(HaveOccurred())
			from := now.Add(-time.Hour * 24)
			Eventually(func(g Gomega) {
				page, cached, err := cachedSessionRecords(ctx, db, sessionRecordQuery{ActivityFrom: &from, Query: "after warm-up"})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(cached).To(BeTrue())
				g.Expect(page.Records).To(HaveLen(1))
				g.Expect(page.Records[0].Key).To(Equal(created.ID.String()))
			}).Should(Succeed())
		})
	})

	Describe("session views", func() {
		// cached serves through the session cache as captain serve does: the
		// middleware puts it on each request's context; uncached has none.
		var cached, uncached *httptest.Server
		BeforeAll(func() {
			mux := http.NewServeMux()
			mux.Handle("/api/v1/sessions/", http.StripPrefix("/api/v1/sessions", SessionHandler()))
			cached = httptest.NewServer(rpchttp.TimingMiddleware(SessionCacheMiddleware(cache)(mux)))
			uncached = httptest.NewServer(rpchttp.TimingMiddleware(mux))
			DeferCleanup(cached.Close)
			DeferCleanup(uncached.Close)
		})
		fetch := func(ctx context.Context, server *httptest.Server, id uuid.UUID) (string, string) {
			response := getSession(ctx, server.URL+"/api/v1/sessions/"+id.String(), "application/json")
			defer response.Body.Close()
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			body, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			return string(body), response.Header.Get("Server-Timing")
		}
		read := func(ctx context.Context, id uuid.UUID) (string, string) { return fetch(ctx, cached, id) }
		message := func(ctx context.Context, id uuid.UUID, text string) {
			Expect(db.PutChatMessage(ctx, database.PutChatMessageInput{
				SessionID: id, ProviderMessageID: uuid.NewString(), Role: "assistant",
				Parts: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":%q}]`, text)),
			})).To(Succeed())
		}

		It("composes a view once and serves later reads from the cache, as the uncached read would", func(ctx SpecContext) {
			id := ids[1]
			message(ctx, id, "the first reply")
			first, timing := read(ctx, id)
			Expect(timing).To(ContainSubstring("compose"))
			second, timing := read(ctx, id)
			Expect(timing).To(ContainSubstring("cache"))
			Expect(timing).NotTo(ContainSubstring("compose"), "a cached read composes nothing")
			Expect(second).To(MatchJSON(first))

			composed, _ := fetch(ctx, uncached, id)
			Expect(second).To(MatchJSON(composed))
		})

		It("refreshes a cached view when the session's transcript changes", func(ctx SpecContext) {
			id := ids[2]
			message(ctx, id, "before the change")
			body, _ := read(ctx, id)
			Expect(body).To(ContainSubstring("before the change"))

			message(ctx, id, "after the change")
			Eventually(func() string { body, _ := read(ctx, id); return body }).Should(ContainSubstring("after the change"))
			Expect(strings.Count(body, "before the change")).To(Equal(1))
		})
	})

	Describe("cache routes", func() {
		// cached carries the cache as serve's middleware does; uncached is a
		// request with no cache, as for another database context.
		var cached, uncached *httptest.Server
		BeforeAll(func() {
			router := route.NewRouter(nil)
			Expect(registerSessionCacheRoutes(router, "/api/captain/cache")).To(Succeed())
			cached = httptest.NewServer(SessionCacheMiddleware(cache)(router))
			uncached = httptest.NewServer(router)
			DeferCleanup(cached.Close)
			DeferCleanup(uncached.Close)
		})
		status := func(ctx context.Context, server *httptest.Server, path string) (int, string) {
			response := getSession(ctx, server.URL+"/api/captain/cache"+path, "application/json")
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			return response.StatusCode, string(body)
		}

		It("serves compact resident picker rows without paging through history", func(ctx SpecContext) {
			Expect(cache.Touch(ctx, ids[0])).To(Succeed())
			code, body := status(ctx, cached, "/session-picker")
			Expect(code).To(Equal(http.StatusOK), body)
			var records []SessionRecord
			Expect(json.Unmarshal([]byte(body), &records)).To(Succeed())
			Expect(records).To(ContainElement(HaveField("Key", ids[0].String())))
			Expect(records).NotTo(ContainElement(HaveField("Key", ids[6].String())))
			Expect(records).To(HaveEach(HaveField("CWD", BeEmpty())))
		})

		It("looks a session row up by id, as the list records it", func(ctx SpecContext) {
			code, body := status(ctx, cached, "/session-rows/"+ids[0].String())
			Expect(code).To(Equal(http.StatusOK), body)
			var record SessionRecord
			Expect(json.Unmarshal([]byte(body), &record)).To(Succeed())
			Expect(record.Key).To(Equal(ids[0].String()))
		})

		DescribeTable("answers 404 for what it cannot serve",
			func(ctx SpecContext, withCache bool, path string) {
				server := uncached
				if withCache {
					server = cached
				}
				code, body := status(ctx, server, path)
				Expect(code).To(Equal(http.StatusNotFound), body)
			},
			Entry("a session that does not exist", true, "/session-rows/"+uuid.Nil.String()),
			Entry("an id that is not a session id", true, "/session-rows/not-a-uuid"),
			Entry("views, which have no lookup", true, "/session-views/"+uuid.Nil.String()),
			Entry("rows without a cache", false, "/session-rows"),
			Entry("changes without a cache", false, "/session-rows/changes"),
		)
	})
	It("renames a non-chat session and immediately serves the new title from the cache", func(ctx SpecContext) {
		id := ids[1]
		req := httptest.NewRequest(http.MethodPatch, "/"+id.String(), strings.NewReader(`{"title":"  Review   dashboard UX "}`)).WithContext(WithSessionCache(ctx, cache))
		response := httptest.NewRecorder()
		SessionHandler().ServeHTTP(response, req)
		Expect(response.Code).To(Equal(200), response.Body.String())
		events, err := cache.Changes().Read(ctx, "", 100)
		Expect(err).NotTo(HaveOccurred())
		Expect(events).NotTo(BeEmpty())
		Expect(events[len(events)-1].Change.Data).NotTo(BeNil())
		Expect(string(*events[len(events)-1].Change.Data)).To(MatchJSON(`{"title":"Review dashboard UX"}`))
		row, err := cache.Row(ctx, id)
		Expect(err).NotTo(HaveOccurred())
		Expect(row.Title).To(HaveValue(Equal("Review dashboard UX")))
		page, err := RunSessionList(req.Context(), SessionListOptions{All: true, Query: "Review dashboard UX", View: "picker"})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Sessions).To(ContainElement(HaveField("Title", "Review dashboard UX")))
		detail, err := runSessionGet(req.Context(), db, SessionGetOptions{ID: id.String(), Primary: true, readPage: true, Tail: 100})
		Expect(err).NotTo(HaveOccurred())
		Expect(detail.Sessions[0].Detail.Title).To(Equal("Review dashboard UX"))
		Expect(detail.Sessions[0].Summary.Title).To(Equal("Review dashboard UX"))
	})
})
