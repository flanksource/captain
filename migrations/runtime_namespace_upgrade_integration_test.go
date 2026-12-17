// Upgrade specs for runtime preset and profile namespaces: records stored before namespaces
// existed land in the empty namespace, and names become unique within a namespace.
package migrations

import (
	"github.com/flanksource/commons-db/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Runtime record namespaces upgrade", func() {
	It("files earlier presets and profiles in the empty namespace and keeps names unique within each namespace", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_runtime_namespace_upgrade"})
		dsn, db := handle.DSN(), handle.SQL()
		Expect(Apply(ctx, dsn)).To(Succeed())
		// Put both tables back as they were before namespaces: no namespace column, and names
		// unique across the whole table.
		for _, table := range []string{"captain_runtime_presets", "captain_runtime_profiles"} {
			_, err := db.ExecContext(ctx, `ALTER TABLE public.`+table+` DROP COLUMN namespace`)
			Expect(err).NotTo(HaveOccurred())
			_, err = db.ExecContext(ctx, `CREATE UNIQUE INDEX `+table+`_name_key ON public.`+table+` (lower(name))`)
			Expect(err).NotTo(HaveOccurred())
		}
		_, err := db.ExecContext(ctx, `INSERT INTO public.captain_runtime_presets (name, scope) VALUES ('Fast', 'global')`)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, `INSERT INTO public.captain_runtime_profiles (name) VALUES ('Review')`)
		Expect(err).NotTo(HaveOccurred())

		Expect(Apply(ctx, dsn)).To(Succeed())
		Expect(Apply(ctx, dsn)).To(Succeed())

		for _, table := range []string{"captain_runtime_presets", "captain_runtime_profiles"} {
			var namespace string
			Expect(db.QueryRowContext(ctx, `SELECT namespace FROM public.`+table).Scan(&namespace)).To(Succeed())
			Expect(namespace).To(BeEmpty(), "%s: an earlier record is in the empty namespace", table)
		}
		_, err = db.ExecContext(ctx, `INSERT INTO public.captain_runtime_presets (namespace, name, scope) VALUES ('acme', 'fast', 'global')`)
		Expect(err).NotTo(HaveOccurred(), "another namespace may reuse an earlier record's name")
		_, err = db.ExecContext(ctx, `INSERT INTO public.captain_runtime_presets (name, scope) VALUES ('FAST', 'global')`)
		Expect(err).To(MatchError(ContainSubstring("captain_runtime_presets_namespace_name_key")),
			"names stay unique within the empty namespace")
		_, err = db.ExecContext(ctx, `INSERT INTO public.captain_runtime_profiles (namespace, name) VALUES ('acme', 'review')`)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ExecContext(ctx, `INSERT INTO public.captain_runtime_profiles (name) VALUES ('REVIEW')`)
		Expect(err).To(MatchError(ContainSubstring("captain_runtime_profiles_namespace_name_key")))
	})
})
