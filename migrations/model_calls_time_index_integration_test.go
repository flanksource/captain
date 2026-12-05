// Tests that model calls are indexed by when they were filed, which gavel's usage rollups read
// across every organization each minute: the calls of the last hours, without a table scan.
package migrations

import (
	"github.com/flanksource/commons-db/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain model calls by time", func() {
	It("indexes model calls by when they were filed", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_model_calls_time"})
		Expect(Apply(ctx, handle.DSN())).To(Succeed())

		var indexDefinition string
		Expect(handle.SQL().QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'captain_model_calls_created_at_idx'`).
			Scan(&indexDefinition)).To(Succeed())
		Expect(indexDefinition).To(ContainSubstring("ON public.captain_model_calls USING btree (created_at)"))
	})
})
