// Tests 05_merge_cross_host_sessions.sql, which unites the rows one conversation was given under
// several host names. It deletes rows, so what matters is what survives.
package migrations

import (
	"context"
	"database/sql"

	"github.com/flanksource/commons-db/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain cross-host session merge", func() {
	const (
		script  = "05_merge_cross_host_sessions.sql"
		ownerID = "11111111-0000-0000-0000-000000000001"
		childID = "11111111-0000-0000-0000-000000000002" // the run's transcript child
		logID   = "11111111-0000-0000-0000-000000000003" // the monitor's log, under the old name
		subID   = "11111111-0000-0000-0000-000000000004" // a sub-agent filed under the log
		runID   = "11111111-0000-0000-0000-000000000005"
	)

	// splitDatabase is a migrated database put back under the key that allowed the split.
	splitDatabase := func(ctx context.Context) (string, *sql.DB) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_merge_cross_host"})
		dsn, db := handle.DSN(), handle.SQL()
		Expect(Apply(ctx, dsn)).To(Succeed())
		for _, statement := range []string{
			`DROP INDEX captain_sessions_provider_identity_key`,
			`CREATE UNIQUE INDEX captain_sessions_provider_identity_key ON captain_sessions (source, host_id, provider_session_id) WHERE provider_session_id IS NOT NULL`,
			`DELETE FROM schema_migration_scripts WHERE scope = '` + Scope + `' AND path = '` + script + `'`,
		} {
			_, err := db.ExecContext(ctx, statement)
			Expect(err).NotTo(HaveOccurred(), statement)
		}
		return dsn, db
	}
	exec := func(ctx context.Context, db *sql.DB, statement string) {
		_, err := db.ExecContext(ctx, statement)
		Expect(err).NotTo(HaveOccurred(), statement)
	}
	text := func(ctx context.Context, db *sql.DB, query string) string {
		var out sql.NullString
		Expect(db.QueryRowContext(ctx, query).Scan(&out)).To(Succeed(), query)
		return out.String
	}

	It("unites a run with the log filed under another host name, losing no message", func(ctx SpecContext) {
		dsn, db := splitDatabase(ctx)
		exec(ctx, db, `INSERT INTO captain_sessions (id, source, host_id, provider_session_id, title, parent_session_id, root_session_id, parent_relation, created_at) VALUES
			('`+ownerID+`', 'captain', 'new', 'conv', 'Run',  NULL, NULL, NULL, now() - interval '3 minutes'),
			('`+childID+`', 'claude',  'new', 'conv', 'Run',  '`+ownerID+`', '`+ownerID+`', 'transcript', now() - interval '1 minute')`)
		exec(ctx, db, `INSERT INTO captain_sessions (id, source, host_id, provider_session_id, path, parent_session_id, root_session_id, parent_relation, created_at) VALUES
			('`+logID+`', 'claude', 'old', 'conv',  '/logs/conv.jsonl', NULL, NULL, NULL, now() - interval '2 minutes'),
			('`+subID+`', 'claude', 'old', 'agent', '/logs/agent.jsonl', '`+logID+`', '`+logID+`', 'agent', now())`)
		// The log's row has the start of the conversation, the child what followed the rename.
		exec(ctx, db, `INSERT INTO captain_turns (id, session_id, turn_index, status, started_at, ended_at) VALUES
			('22222222-0000-0000-0000-000000000001', '`+logID+`',   0, 'ended', now() - interval '9 minutes', now() - interval '8 minutes'),
			('22222222-0000-0000-0000-000000000002', '`+logID+`',   1, 'open',  now() - interval '7 minutes', NULL),
			('22222222-0000-0000-0000-000000000003', '`+childID+`', 1, 'ended', now() - interval '7 minutes', now() - interval '6 minutes'),
			('22222222-0000-0000-0000-000000000004', '`+childID+`', 2, 'open',  now() - interval '5 minutes', NULL)`)
		exec(ctx, db, `INSERT INTO captain_model_calls (turn_id, call_index, model, input_tokens) VALUES
			('22222222-0000-0000-0000-000000000001', 0, 'm', 1), ('22222222-0000-0000-0000-000000000002', 0, 'm', 10),
			('22222222-0000-0000-0000-000000000003', 0, 'm', 100), ('22222222-0000-0000-0000-000000000004', 0, 'm', 1000)`)
		exec(ctx, db, `INSERT INTO captain_messages (session_id, turn_id, sequence, provider_message_id, role, parts) VALUES
			('`+logID+`',   '22222222-0000-0000-0000-000000000001', 1,  'm1', 'user', '["first"]'),
			('`+logID+`',   '22222222-0000-0000-0000-000000000002', 2,  'm2', 'user', '["cut"]'),
			('`+logID+`',   NULL,                                   -1, 'n1', 'user', '["notice from the log"]'),
			('`+childID+`', '22222222-0000-0000-0000-000000000003', 2,  'm2', 'user', '["cut, then completed"]'),
			('`+childID+`', '22222222-0000-0000-0000-000000000004', 3,  'm3', 'user', '["last"]'),
			('`+childID+`', NULL,                                   -1, 'n2', 'user', '["notice from the run"]')`)
		exec(ctx, db, `INSERT INTO captain_session_sources (session_id, source_kind, path, byte_offset, observed_size, last_event_key)
			VALUES ('`+logID+`', 'claude', '/logs/conv.jsonl', 900, 900, '3')`)
		exec(ctx, db, `INSERT INTO captain_session_processes (session_id, host_id, boot_id, pid, process_started_at, status) VALUES
			('`+logID+`', 'old', 'boot', 1, now() - interval '2 minutes', 'running'),
			('`+childID+`', 'new', 'boot', 1, now() - interval '1 minute', 'running')`)
		exec(ctx, db, `INSERT INTO captain_prompt_runs (id, session_id, root_session_id, execution_session_id)
			VALUES ('`+runID+`', '`+ownerID+`', '`+ownerID+`', '`+childID+`')`)

		Expect(Apply(ctx, dsn)).To(Succeed())

		merged := func() []string {
			return []string{
				text(ctx, db, `SELECT string_agg(id::text, ',' ORDER BY id) FROM captain_sessions`),
				text(ctx, db, `SELECT string_agg(sequence || ' ' || (parts ->> 0), '; ' ORDER BY sequence) FROM captain_messages WHERE session_id = '`+childID+`'`),
				text(ctx, db, `SELECT string_agg(t.turn_index || ' ' || t.status || ' ' || c.input_tokens, '; ' ORDER BY t.turn_index)
					FROM captain_turns t JOIN captain_model_calls c ON c.turn_id = t.id WHERE t.session_id = '`+childID+`'`),
				text(ctx, db, `SELECT concat_ws(' ', host_id, path, title, parent_session_id, root_session_id, parent_relation) FROM captain_sessions WHERE id = '`+childID+`'`),
				text(ctx, db, `SELECT concat_ws(' ', parent_session_id, root_session_id) FROM captain_sessions WHERE id = '`+subID+`'`),
				text(ctx, db, `SELECT concat_ws(' ', session_id, observed_size, coalesce(last_event_key, 'replay')) FROM captain_session_sources`),
				text(ctx, db, `SELECT string_agg(host_id || ' ' || (ended_at IS NULL)::text, '; ' ORDER BY host_id) FROM captain_session_processes WHERE session_id = '`+childID+`'`),
				text(ctx, db, `SELECT execution_session_id::text FROM captain_prompt_runs`),
				text(ctx, db, `SELECT count(*)::text FROM captain_messages m JOIN captain_turns t ON t.id = m.turn_id WHERE t.session_id <> m.session_id`),
			}
		}
		want := []string{
			ownerID + "," + childID + "," + subID,
			"-3 notice from the log; -1 notice from the run; 1 first; 2 cut, then completed; 3 last",
			"0 ended 1; 1 ended 100; 2 open 1000",
			"old /logs/conv.jsonl Run " + ownerID + " " + ownerID + " transcript",
			childID + " " + ownerID,
			childID + " 0 replay",
			"new true; old false",
			childID,
			"0",
		}
		Expect(merged()).To(Equal(want))

		exec(ctx, db, `DELETE FROM schema_migration_scripts WHERE scope = '`+Scope+`' AND path = '`+script+`'`)
		Expect(Apply(ctx, dsn)).To(Succeed())
		Expect(merged()).To(Equal(want), "a second run changes nothing")

		_, err := db.ExecContext(ctx, `INSERT INTO captain_sessions (source, host_id, provider_session_id) VALUES ('claude', 'third', 'conv')`)
		Expect(err).To(MatchError(ContainSubstring("captain_sessions_provider_identity_key")))
	})

	It("keeps one parent for a sub-agent two sessions hold, and follows parents that merge themselves", func(ctx SpecContext) {
		dsn, db := splitDatabase(ctx)
		exec(ctx, db, `INSERT INTO captain_sessions (id, source, host_id, provider_session_id, parent_session_id, root_session_id, parent_relation, created_at) VALUES
			('33333333-0000-0000-0000-000000000001', 'claude', 'old', 'root', NULL, NULL, NULL, now() - interval '4 minutes'),
			('33333333-0000-0000-0000-000000000002', 'claude', 'new', 'root', NULL, NULL, NULL, now() - interval '3 minutes')`)
		exec(ctx, db, `INSERT INTO captain_sessions (id, source, host_id, provider_session_id, parent_session_id, root_session_id, parent_relation, created_at) VALUES
			('33333333-0000-0000-0000-000000000003', 'claude', 'old', 'agent', '33333333-0000-0000-0000-000000000001', '33333333-0000-0000-0000-000000000001', 'agent', now() - interval '2 minutes'),
			('33333333-0000-0000-0000-000000000004', 'claude', 'new', 'agent', '33333333-0000-0000-0000-000000000002', '33333333-0000-0000-0000-000000000002', 'agent', now() - interval '1 minute')`)
		// The later root holds the transcript, so it survives and the earlier agent moves to it.
		exec(ctx, db, `INSERT INTO captain_messages (session_id, sequence, role, parts) VALUES ('33333333-0000-0000-0000-000000000002', 1, 'user', '[]')`)

		Expect(Apply(ctx, dsn)).To(Succeed())

		Expect(text(ctx, db, `SELECT string_agg(concat_ws(' ', right(id::text, 1), right(parent_session_id::text, 1), right(root_session_id::text, 1)), '; ' ORDER BY id) FROM captain_sessions`)).
			To(Equal("2; 3 2 2"))
	})

	It("refuses diverged transcripts and leaves every row", func(ctx SpecContext) {
		dsn, db := splitDatabase(ctx)
		exec(ctx, db, `INSERT INTO captain_sessions (id, source, host_id, provider_session_id) VALUES
			('`+childID+`', 'claude', 'new', 'conv'), ('`+logID+`', 'claude', 'old', 'conv')`)
		exec(ctx, db, `INSERT INTO captain_messages (session_id, sequence, provider_message_id, role, parts) VALUES
			('`+childID+`', 1, 'mine', 'user', '[]'), ('`+logID+`', 1, 'theirs', 'user', '[]')`)

		Expect(Apply(ctx, dsn)).To(MatchError(ContainSubstring("diverged transcripts")))

		Expect(text(ctx, db, `SELECT count(*) || ' ' || (SELECT count(*) FROM captain_messages) FROM captain_sessions`)).To(Equal("2 2"))
	})
})
