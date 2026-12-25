package database

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/flanksource/captain/migrations"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// The host shares one pool with two Captain installs. Neither is in public, which
// stays empty, and the pool's search path reaches neither: it finds the host's own
// tables, one of which has the name of a Captain table. "user" is a reserved word.
var _ = Describe("Captain on a host's connection", Ordered, ContinueOnFailure, func() {
	const (
		first  = "captain_one"
		second = "user"
	)
	var (
		handle *dbtest.DB
		host   *gorm.DB
	)

	use := func(schemaName string) *DB {
		GinkgoHelper()
		db, err := Use(host, WithSchema(schemaName))
		Expect(err).NotTo(HaveOccurred())
		return db
	}
	scalar := func(db *gorm.DB, query string, args ...any) (value string) {
		GinkgoHelper()
		Expect(db.Raw(query, args...).Row().Scan(&value)).To(Succeed())
		return value
	}

	clear := func(db *DB) error {
		return db.Gorm().Exec(`DELETE FROM ` + db.Relation("captain_sessions")).Error
	}

	BeforeAll(func(ctx SpecContext) {
		handle = dbtest.ForGinkgo(dbtest.Options{Name: "captain_host_schema"})
		Expect(Migrate(ctx, handle.DSN(), WithSchema(first))).To(Succeed())
		Expect(Migrate(ctx, handle.DSN(), WithSchema(second))).To(Succeed())

		var err error
		host, err = gorm.Open(postgres.Open(handle.DSN()+"&search_path=host_app"), &gorm.Config{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			pool, err := host.DB()
			Expect(err).NotTo(HaveOccurred())
			Expect(pool.Close()).To(Succeed())
		})
		Expect(host.Exec(`CREATE SCHEMA host_app;
			CREATE TABLE host_app.captain_sessions (id uuid PRIMARY KEY);
			CREATE TABLE host_app.run_links (prompt_run_id uuid);
			CREATE TABLE host_app.row_calls (tbl text, op text);
			CREATE FUNCTION host_app.on_row(p_table text, p_op text, p_id uuid, p_session_id uuid,
				p_root_session_id uuid, p_prompt_run_id uuid) RETURNS void LANGUAGE sql
				SET search_path = host_app AS $$ INSERT INTO row_calls VALUES (p_table, p_op) $$`).Error).To(Succeed())
	})

	AfterAll(func() {
		Expect(scalar(host, `SELECT count(*) FROM pg_class WHERE relnamespace = 'public'::regnamespace`)).To(Equal("0"), "public is not used")
		Expect(scalar(host, `SELECT count(*) FROM captain_sessions`)).To(Equal("0"), "the host's own table is not used")
		Expect(scalar(host, `SHOW search_path`)).To(Equal("host_app"), "the host's search path is not changed")
	})

	// exercise writes through every trigger family and reads through the views,
	// the overview functions and raw SQL. It returns the session's ID.
	exercise := func(ctx context.Context, db *DB, title string) uuid.UUID {
		GinkgoHelper()
		now := time.Now().UTC().Truncate(time.Second)
		turnIndex := 0
		session, err := db.IngestTranscript(ctx, IngestTranscriptInput{
			Session: IngestSessionInput{ProviderSessionID: "shared", Source: "codex", HostID: "host", Path: "/t/shared.jsonl",
				Project: "p", CWD: "/p", Title: title, StartedAt: &now, LastActivityAt: &now},
			Source: IngestSourceInput{SourceKind: "transcript", Path: "/t/shared.jsonl", ObservedModTime: now, ParserVersion: 1},
			Turns: []IngestTurn{{ProviderTurnID: "t0", Status: TurnStatusEnded, StartedAt: &now, EndedAt: &now,
				Call: &IngestModelCall{Model: "m", Provider: "openai", InputTokens: 3, OutputTokens: 2, StartedAt: &now, EndedAt: &now}}},
			Messages: []IngestMessage{{Sequence: 1, ProviderMessageID: "m1", Role: "user", TurnIndex: &turnIndex,
				PartsJSON: json.RawMessage(`[{"type":"text","text":"hello"}]`), SourceLine: 1, OccurredAt: &now}},
		})
		Expect(err).NotTo(HaveOccurred())

		run, err := db.CreatePromptRun(ctx, CreatePromptRunInput{SessionID: session.ID})
		Expect(err).NotTo(HaveOccurred())
		plan, err := db.CreateOrGetPlan(ctx, CreatePlanInput{SourceSessionID: session.ID, SourcePromptRunID: &run.ID, Title: title})
		Expect(err).NotTo(HaveOccurred())
		_, err = db.AppendPlanRevision(ctx, AppendPlanRevisionInput{PlanID: plan.ID, PlanMarkdown: "# " + title})
		Expect(err).NotTo(HaveOccurred())
		expires := time.Now().Add(time.Hour)
		_, err = db.EnqueuePrompt(ctx, TurnRequest{SessionID: session.ID, IdempotencyKey: "k", ExpiresAt: &expires,
			Request: map[string]any{"messages": []any{map[string]any{"id": "q1"}}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(db.FlushOverview(ctx)).To(Succeed())

		page, err := db.ListSessionSummaries(ctx, SessionListFilter{IncludeTotal: true, Limit: 10})
		Expect(err).NotTo(HaveOccurred())
		Expect(page.Total).To(BeEquivalentTo(1))
		Expect(page.Rows).To(HaveLen(1))
		Expect(page.Rows[0].Title).To(HaveValue(Equal(title)))
		messages, err := db.ListThreadTranscriptMessages(ctx, session.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(HaveLen(1))
		overviews, err := db.ListPromptRunOverviews(ctx, PromptRunOverviewFilter{SessionID: &session.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(overviews).To(HaveLen(1))
		for _, view := range []string{"captain_session_overview", "captain_session_turns", "captain_session_agents",
			"captain_session_costs", "captain_session_plans", "captain_prompt_run_overview"} {
			Expect(scalar(db.Gorm(), `SELECT count(*) FROM `+db.Relation(view))).To(Equal("1"), view)
		}
		stats, err := db.SessionStorageStats(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(stats.LiveRows).To(BeEquivalentTo(1))
		return session.ID
	}

	It("keeps two installs on one pool apart", func(ctx SpecContext) {
		one, two := use(first), use(second)
		oneID, twoID := exercise(ctx, one, "from one"), exercise(ctx, two, "from two")
		Expect(oneID).NotTo(Equal(twoID))

		_, err := one.GetSession(ctx, twoID)
		Expect(err).To(MatchError(ErrSessionNotFound))
		Expect(clear(two)).To(Succeed())
		session, err := one.GetSession(ctx, oneID)
		Expect(err).NotTo(HaveOccurred())
		Expect(session.Title).To(Equal("from one"))
	})

	It("rolls Captain's and the host's writes back together", func(ctx SpecContext) {
		before := scalar(host, `SELECT count(*) FROM captain_one.captain_sessions`)
		abort := errors.New("abort")
		Expect(use(second).Transaction(ctx, func(tx *DB) error {
			exercise(ctx, tx, "rolled back")
			Expect(tx.Gorm().Exec(`INSERT INTO run_links VALUES (gen_random_uuid())`).Error).To(Succeed())
			return abort
		})).To(MatchError(abort))
		Expect(host.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			db, err := Use(tx, WithSchema(second))
			Expect(err).NotTo(HaveOccurred())
			exercise(ctx, db, "rolled back")
			return abort
		})).To(MatchError(abort))
		Expect(scalar(host, `SELECT count(*) FROM run_links`)).To(Equal("0"))
		Expect(scalar(host, `SELECT count(*) FROM "user".captain_sessions`)).To(Equal("0"))
		Expect(scalar(host, `SELECT count(*) FROM captain_one.captain_sessions`)).To(Equal(before))
	})

	It("works on Captain's own connection", func(ctx SpecContext) {
		db, err := Open(ctx, WithDSN(handle.DSN()), WithSchema(second))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
		exercise(ctx, db, "own connection")
		Expect(clear(db)).To(Succeed())
	})

	It("honours the host's delete guards and row hooks", func(ctx SpecContext) {
		db := use(second)
		Expect(db.RegisterRowHook(ctx, RowHook{Table: RowHookSessions, Function: "on_row" + RowHookSignature, Owner: "host"})).To(Succeed())
		Expect(db.RegisterDeleteGuard(ctx, DeleteGuard{Table: DeleteGuardPromptRuns,
			HostTable: "host_app.run_links", HostColumn: "prompt_run_id", Owner: "host"})).To(Succeed())
		session, err := db.CreateOrGetSession(ctx, CreateSessionInput{ProviderSessionID: "guarded", Source: "codex", HostID: "host"})
		Expect(err).NotTo(HaveOccurred())
		run, err := db.CreatePromptRun(ctx, CreatePromptRunInput{SessionID: session.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(host.Exec(`INSERT INTO run_links VALUES (?)`, run.ID).Error).To(Succeed())

		Expect(clear(db)).To(MatchError(ContainSubstring("23503")))
		Expect(scalar(host, `SELECT count(*) FROM row_calls WHERE tbl = 'captain_sessions' AND op = 'INSERT'`)).To(Equal("1"))
	})

	// A function that names objects without a schema is only as safe as its path.
	// captain_row_hook_tables returns a constant and names none.
	It("pins every function's search path to the install", func() {
		for schemaName, path := range map[string]string{
			first: "pg_catalog, captain_one, pg_temp", second: `pg_catalog, "user", pg_temp`,
		} {
			Expect(scalar(host, `SELECT coalesce(string_agg(proname, ', '), '') FROM pg_proc
				WHERE pronamespace = to_regnamespace(quote_ident(?)) AND proname LIKE 'captain_%' AND proname <> 'captain_row_hook_tables'
				  AND coalesce(array_to_string(proconfig, ';'), '') NOT IN ('search_path=pg_catalog', 'search_path=' || ?)`,
				schemaName, path)).To(BeEmpty(), schemaName)
		}
	})

	It("does not let a temporary table stand in for Captain's", func(ctx SpecContext) {
		Expect(host.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			Expect(tx.Exec(`CREATE TEMP TABLE captain_sessions (LIKE captain_one.captain_sessions INCLUDING ALL) ON COMMIT DROP`).Error).To(Succeed())
			db, err := Use(tx, WithSchema(first))
			Expect(err).NotTo(HaveOccurred())
			session, err := db.CreateOrGetSession(ctx, CreateSessionInput{ProviderSessionID: "temp", Source: "codex", HostID: "host", Title: "real"})
			Expect(err).NotTo(HaveOccurred())
			Expect(db.FlushOverview(ctx)).To(Succeed())
			Expect(scalar(tx, `SELECT title FROM captain_one.captain_session_overview_rows WHERE id = ?`, session.ID)).To(Equal("real"))
			return nil
		})).To(Succeed())
	})

	It("changes nothing on a second apply", func(ctx SpecContext) {
		state := func() string {
			return scalar(host, `SELECT md5(string_agg(entry, ',' ORDER BY entry)) FROM (
				SELECT 'c' || oid || xmin::text FROM pg_class WHERE relnamespace = '"user"'::regnamespace
				UNION ALL SELECT 'p' || oid || xmin::text FROM pg_proc WHERE pronamespace = '"user"'::regnamespace
				UNION ALL SELECT 's' || path || xmin::text FROM "user".schema_migration_scripts) state(entry)`)
		}
		before := state()
		Expect(migrations.Apply(ctx, handle.DSN(), migrations.WithSchema(second))).To(Succeed())
		Expect(state()).To(Equal(before))
	})
})
