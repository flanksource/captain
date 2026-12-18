package migrations

import (
	"github.com/flanksource/commons-db/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain view rebuilds", func() {
	It("preserves nested host views and rolls back an incompatible rebuild", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_view_rebuild"})
		Expect(Apply(ctx, handle.DSN())).To(Succeed())
		db := handle.SQL()
		script, err := schemaFS.ReadFile("60_view_session_overview.sql")
		Expect(err).NotTo(HaveOccurred())

		// Force a shape change even when the checked-in scripts agree.
		_, err = db.ExecContext(ctx, `
			ALTER VIEW captain_session_overview RENAME COLUMN slug TO retired`)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, `
			CREATE SCHEMA host;
			CREATE VIEW host.todo_issue_overview WITH (security_barrier = true) AS
			  SELECT id, title FROM captain_session_overview;
			COMMENT ON VIEW host.todo_issue_overview IS 'Host''s issues';
			GRANT SELECT ON host.todo_issue_overview TO PUBLIC;
			CREATE VIEW host.dashboard AS
			  SELECT t.id FROM host.todo_issue_overview t JOIN captain_session_overview s USING (id)`)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, string(script))
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, `SELECT id FROM host.dashboard LIMIT 0`)
		Expect(err).NotTo(HaveOccurred())
		var preserved bool
		Expect(db.QueryRowContext(ctx, `
			SELECT obj_description(oid, 'pg_class') = 'Host''s issues'
			  AND relowner = current_user::regrole
			  AND 'security_barrier=true' = ANY(reloptions)
			  AND EXISTS (SELECT FROM aclexplode(relacl) WHERE grantee = 0 AND privilege_type = 'SELECT')
			FROM pg_class WHERE oid = 'host.todo_issue_overview'::regclass`).Scan(&preserved)).To(Succeed())
		Expect(preserved).To(BeTrue())

		_, err = db.ExecContext(ctx, `
			ALTER VIEW captain_session_overview RENAME COLUMN slug TO retired;
			CREATE VIEW host.legacy AS SELECT retired FROM captain_session_overview`)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, string(script))
		Expect(err).To(MatchError(ContainSubstring("host.legacy")))
		Expect(err.Error()).To(ContainSubstring("retired"))
		_, err = db.ExecContext(ctx, `SELECT retired FROM host.legacy LIMIT 0`)
		Expect(err).NotTo(HaveOccurred())
	})
})
