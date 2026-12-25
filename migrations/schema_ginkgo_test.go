package migrations

import (
	"io/fs"
	"path"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("schema-scoped Captain migrations", func() {
	read := func(filesystem fs.FS, name string) string {
		GinkgoHelper()
		content, err := fs.ReadFile(filesystem, name)
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}

	DescribeTable("names the selected schema only where sqlglot needs it", func(schemaName string) {
		filesystem, err := schemaFilesystem(schemaName)
		Expect(err).NotTo(HaveOccurred())

		activity := read(filesystem, "definitions/captain_touch_session_activity.sql")
		Expect(activity).To(ContainSubstring(`CREATE OR REPLACE FUNCTION "` + schemaName + `".captain_touch_session_activity()`))
		Expect(activity).To(ContainSubstring(`SET search_path = pg_catalog, "` + schemaName + `", pg_temp`))
		Expect(activity).To(ContainSubstring("UPDATE captain_sessions"), "bodies resolve through the search path")
		Expect(read(filesystem, "definitions/triggers_state.sql")).To(ContainSubstring(`ON "` + schemaName + `".captain_sessions`))

		Expect(fs.WalkDir(schemaFS, ".", func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || path.Dir(name) == definitionsDir || slices.Contains(frozenScripts, name) {
				return err
			}
			Expect(read(filesystem, name)).To(Equal(read(schemaFS, name)), name)
			return nil
		})).To(Succeed())
	}, Entry("default", DefaultSchema), Entry("custom", "agent_namespace_context"), Entry("reserved word", "user"))

	It("keeps the text, and so the hash, of the scripts that must not run twice", func() {
		for _, name := range frozenScripts {
			original := read(schemaFS, name)
			Expect(renderFrozenScript(original, DefaultSchema)).To(Equal(original), name)
			Expect(renderFrozenScript(original, "agent_context")).To(And(
				ContainSubstring(" agent_context.captain_"), Not(ContainSubstring(DefaultSchema+"."))), name)
			Expect(renderFrozenScript(original, "user")).To(ContainSubstring(` "user".captain_`), name)
		}
	})

	DescribeTable("renders a definition", func(definition, expected string) {
		Expect(renderDefinitions(definition, "cap")).To(Equal(expected))
	},
		Entry("leaves bodies, strings and comments alone",
			"-- CREATE VIEW x\nCREATE FUNCTION f() RETURNS text LANGUAGE sql SET search_path FROM CURRENT AS $$ SELECT 'é; SET search_path FROM CURRENT' FROM t $$;\n",
			"-- CREATE VIEW x\nCREATE FUNCTION \"cap\".f() RETURNS text LANGUAGE sql SET search_path = pg_catalog, \"cap\", pg_temp AS $$ SELECT 'é; SET search_path FROM CURRENT' FROM t $$;\n"),
		Entry("a trigger by its table",
			"CREATE CONSTRAINT TRIGGER g AFTER INSERT ON t DEFERRABLE FOR EACH ROW EXECUTE FUNCTION f('t')",
			"CREATE CONSTRAINT TRIGGER g AFTER INSERT ON \"cap\".t DEFERRABLE FOR EACH ROW EXECUTE FUNCTION f('t')"),
		Entry("grants and comments",
			"REVOKE ALL ON FUNCTION f(uuid) FROM PUBLIC; COMMENT ON VIEW v IS 'on t';",
			"REVOKE ALL ON FUNCTION \"cap\".f(uuid) FROM PUBLIC; COMMENT ON VIEW \"cap\".v IS 'on t';"),
	)

	DescribeTable("rejects a definition", func(definition, message string) {
		_, err := renderDefinitions(definition, "cap")
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("that names its schema", "CREATE VIEW public.v AS SELECT 1", "public.v names a schema"),
		Entry("of a kind it does not know", "ALTER TABLE t ADD c int", "unsupported definition"),
	)

	It("rejects invalid schemas", func() {
		_, err := schemaFilesystem(strings.Repeat("x", 64))
		Expect(err).To(HaveOccurred())
	})

	It("uses a stable schema-specific advisory lock", func() {
		Expect(migrationLockKey(DefaultSchema)).To(Equal(captainMigrationLockKey))
		Expect(migrationLockKey("agent_namespace_one")).To(Equal(migrationLockKey("agent_namespace_one")))
		Expect(migrationLockKey("agent_namespace_one")).NotTo(Equal(migrationLockKey("agent_namespace_two")))
	})
})
