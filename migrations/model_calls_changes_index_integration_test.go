// Tests that model calls are indexed by when they last changed, which gavel's usage rollups poll to
// find the calls inserted or updated since their last read, without a table scan.
package migrations

import (
	"github.com/flanksource/commons-db/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Captain model call changes", func() {
	It("indexes model calls by when they last changed", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_model_calls_changes"})
		Expect(Apply(ctx, handle.DSN())).To(Succeed())

		var indexDefinition string
		Expect(handle.SQL().QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
			WHERE schemaname = 'public' AND indexname = 'captain_model_calls_updated_at_idx'`).
			Scan(&indexDefinition)).To(Succeed())
		Expect(indexDefinition).To(ContainSubstring("ON public.captain_model_calls USING btree (updated_at)"))
	})
})
