package migrations

import (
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
			migrate.WithName(Scope), migrate.WithDefinitions("definitions"), migrate.WithExclude(bundle.Exclude...))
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

	// A host with no prior script ledger can retain Captain's scope. Two
	// independently populated ledgers require per-source scopes in sqlglot.
	DescribeTable("combines a host with Captain in one apply", func(ctx SpecContext, existing bool) {
		h := dbtest.ForGinkgo(dbtest.Options{Name: "captain_combined"})
		if existing {
			Expect(Apply(ctx, h.DSN())).To(Succeed())
		}
		bundle, err := Bundle(DefaultSchema)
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
		files["definitions/host.sql"] = &fstest.MapFile{Data: []byte(`CREATE VIEW public.git_repo_overview AS SELECT id FROM public.captain_sessions;`)}
		ledger := func() string {
			var rows string
			Expect(h.SQL().QueryRowContext(ctx, `SELECT string_agg(scope || path || xmin::text, ',' ORDER BY scope,path) FROM schema_migration_scripts`).Scan(&rows)).To(Succeed())
			return rows
		}
		var before string
		if existing {
			before = ledger()
		}
		Expect(migrate.Apply(ctx, h.DSN(), files, migrate.WithName(Scope), migrate.WithDefinitions("definitions"), migrate.WithExclude(bundle.Exclude...))).To(Succeed())
		if existing {
			Expect(ledger()).To(Equal(before))
		}
		_, err = h.SQL().ExecContext(ctx, `SELECT id FROM git_repo_overview`)
		Expect(err).NotTo(HaveOccurred())
	}, Entry("on an empty database", false), Entry("after standalone Captain", true))
})
