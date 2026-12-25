package migrations

import (
	"fmt"
	"io/fs"
	"testing/fstest"

	"github.com/flanksource/commons-db/dbtest"
	"github.com/flanksource/sqlglot-go/database/migrate"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain migration ownership", func() {
	It("declares every live function, view and trigger installed by a fresh apply", func(ctx SpecContext) {
		h := dbtest.ForGinkgo(dbtest.Options{Name: "captain_definitions"})
		Expect(Apply(ctx, h.DSN())).To(Succeed())
		bundle, err := Bundle(DefaultSchema)
		Expect(err).NotTo(HaveOccurred())
		// Preview without standalone protection: a script-only object would be dropped.
		plan, err := migrate.PreviewBundle(ctx, h.SQL(), "postgres", bundle.FS,
			migrate.WithName(Scope), migrate.WithDefinitions("definitions"), migrate.WithExclude(bundle.Exclude...),
			migrate.WithScriptSources(bundle.ScriptSources))
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Artifact).NotTo(BeNil())
		Expect(plan.Artifact.Changes).To(BeEmpty())
	})

	It("preserves host objects during standalone reconciliation", func(ctx SpecContext) {
		h := dbtest.ForGinkgo(dbtest.Options{Name: "captain_shared"})
		Expect(Apply(ctx, h.DSN())).To(Succeed())
		_, err := h.SQL().ExecContext(ctx, `
			CREATE TABLE git_repos (id integer);
			CREATE VIEW git_repo_overview AS SELECT id FROM git_repos;
			CREATE VIEW git_worktree_overview AS SELECT * FROM git_repo_overview;
			CREATE VIEW "host/a" AS SELECT * FROM git_worktree_overview;
			CREATE FUNCTION gavel_touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.id := NEW.id + 1; RETURN NEW; END';
			CREATE TRIGGER git_touch BEFORE INSERT ON git_repos FOR EACH ROW EXECUTE FUNCTION gavel_touch();
			CREATE FUNCTION captainx() RETURNS integer LANGUAGE sql AS 'SELECT 7';
			CREATE TRIGGER host_touch AFTER INSERT ON captain_sessions FOR EACH ROW EXECUTE FUNCTION captain_set_updated_at();`)
		Expect(err).NotTo(HaveOccurred())
		Expect(Apply(ctx, h.DSN())).To(Succeed())
		_, err = h.SQL().ExecContext(ctx, `INSERT INTO git_repos VALUES (captainx())`)
		Expect(err).NotTo(HaveOccurred())
		var id int
		Expect(h.SQL().QueryRowContext(ctx, `SELECT id FROM "host/a"`).Scan(&id)).To(Succeed())
		Expect(id).To(Equal(8))
		Expect(h.SQL().QueryRowContext(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname='host_touch' AND tgrelid='captain_sessions'::regclass`).Scan(&id)).To(Succeed())
		Expect(id).To(Equal(1))
	})

	// The ID keys the ledger, so a folder in it would run every script again on
	// databases migrated before the scripts moved into scripts/.
	DescribeTable("records every script by file name, without its folder", func(ctx SpecContext, schema string) {
		h := dbtest.ForGinkgo(dbtest.Options{Name: "captain_script_ids"})
		Expect(Apply(ctx, h.DSN(), WithSchema(schema))).To(Succeed())
		embedded, err := fs.Glob(schemaFS, "scripts/*.sql")
		Expect(err).NotTo(HaveOccurred())
		var recorded []string
		rows, err := h.SQL().QueryContext(ctx, fmt.Sprintf(`SELECT path FROM %s.schema_migration_scripts`, schema))
		Expect(err).NotTo(HaveOccurred())
		defer func() { Expect(rows.Close()).To(Succeed()) }()
		for rows.Next() {
			var id string
			Expect(rows.Scan(&id)).To(Succeed())
			Expect(id).NotTo(ContainSubstring("/"))
			recorded = append(recorded, "scripts/"+id)
		}
		Expect(rows.Err()).NotTo(HaveOccurred())
		Expect(recorded).To(ConsistOf(embedded))
	}, Entry("in public", DefaultSchema), Entry("in another schema", "agent_namespace_ids"))

	// A host with no prior script ledger can retain Captain's scope. Two
	// independently populated ledgers require per-source scopes in sqlglot.
	DescribeTable("combines a host with Captain in one apply", func(ctx SpecContext, schema string, existing bool) {
		h := dbtest.ForGinkgo(dbtest.Options{Name: "captain_combined"})
		if existing {
			Expect(Apply(ctx, h.DSN(), WithSchema(schema))).To(Succeed())
		}
		bundle, err := Bundle(schema)
		Expect(err).NotTo(HaveOccurred())
		files := fstest.MapFS{}
		Expect(fs.WalkDir(bundle.FS, ".", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := fs.ReadFile(bundle.FS, path)
			files[path] = &fstest.MapFile{Data: data}
			return err
		})).To(Succeed())
		files["tables/host.pg.hcl"] = &fstest.MapFile{Data: []byte(`table "git_repos" {
			schema = schema.public
			column "id" { type = integer }
		}`)}
		files["definitions/host.sql"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`CREATE VIEW %[1]s.git_repo_overview AS SELECT id FROM %[1]s.captain_sessions;`, schema))}
		files["scripts/host.sql"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(`INSERT INTO %s.git_repos VALUES (1);`, schema))}
		ledger := func() string {
			var rows string
			Expect(h.SQL().QueryRowContext(ctx, fmt.Sprintf(`SELECT string_agg(scope || path || xmin::text, ',' ORDER BY scope,path)
				FROM %s.schema_migration_scripts WHERE path <> 'scripts/host.sql'`, schema)).Scan(&rows)).To(Succeed())
			return rows
		}
		var before string
		if existing {
			before = ledger()
		}
		hostApply := func() {
			Expect(migrate.Apply(ctx, h.DSN(), files, migrate.WithName(Scope), migrate.WithSchema(schema),
				migrate.WithDefinitions("definitions"), migrate.WithExclude(bundle.Exclude...),
				migrate.WithScriptSources(bundle.ScriptSources))).To(Succeed())
		}
		hostApply()
		if existing {
			Expect(ledger()).To(Equal(before))
		}
		before = ledger()
		hostApply()
		Expect(ledger()).To(Equal(before))
		var hostRuns int
		Expect(h.SQL().QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.git_repos`, schema)).Scan(&hostRuns)).To(Succeed())
		Expect(hostRuns).To(Equal(1), "the host's script keeps its own ID and runs once")
		_, err = h.SQL().ExecContext(ctx, fmt.Sprintf(`SELECT id FROM %s.git_repo_overview`, schema))
		Expect(err).NotTo(HaveOccurred())
	},
		Entry("on an empty database", DefaultSchema, false),
		Entry("after standalone Captain", DefaultSchema, true),
		Entry("after standalone Captain in another schema", "agent_namespace_host", true),
	)
})
