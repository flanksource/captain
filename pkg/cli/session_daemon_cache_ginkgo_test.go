package cli

import (
	"time"

	"github.com/flanksource/captain/pkg/database"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex daemon live sessions in the resident cache", func() {
	It("matches only local Codex rows and counts older rows with the same loaded IDs", func() {
		id := uuid.NewString()
		query := sessionRecordQuery{LiveOnly: true, CodexHost: "local", LoadedCodex: map[string]string{id: "/home/acme/.codex"}}
		match, err := sessionRowMatcher(query)
		Expect(err).NotTo(HaveOccurred())
		row := database.SessionCacheRow{SessionListSummary: database.SessionListSummary{
			ID: uuid.New(), ProviderSessionID: &id, Source: "codex", HostID: "local", ActivityState: "idle",
		}}
		Expect(match(row)).To(BeTrue())
		Expect(query.record(row.SessionListSummary).Live).To(HaveField("Status", "idle"))
		older := olderThanWindow(query, time.Now())
		Expect(older.LoadedCodexIDs).To(Equal([]string{id}))
		Expect(older.CodexHost).To(Equal("local"))
		row.HostID = "other"
		Expect(match(row)).To(BeFalse())
		row.HostID, row.Source = "local", "claude"
		Expect(match(row)).To(BeFalse())
		row.Live = true
		Expect(match(row)).To(BeTrue())
	})
})
