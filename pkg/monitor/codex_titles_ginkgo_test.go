package monitor

import (
	"os"
	"path/filepath"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex index renames", func() {
	It("updates a session without a transcript append and preserves a subsequent user rename", func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_codex_titles"})
		db, err := database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		home := GinkgoT().TempDir()
		id := uuid.NewString()
		row, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{HostID: "local", Source: "codex", ProviderSessionID: id, Title: "Prompt"})
		Expect(err).NotTo(HaveOccurred())
		m := &Monitor{db: db, cfg: Config{HostID: "local"}}
		seen := map[string]os.FileInfo{}
		refresh := func(name string) {
			Expect(os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(`{"id":"`+id+`","thread_name":"`+name+`"}`), 0600)).To(Succeed())
			Expect(m.syncCodexTitles(ctx, home, seen)).To(Succeed())
		}
		refresh("Native")
		Expect(db.GetSession(ctx, row.ID)).To(HaveField("Title", "Native"))
		_, err = db.SetSessionTitle(ctx, database.SetSessionTitleInput{ID: row.ID, Source: database.SessionTitleUser, Title: "Manual"})
		Expect(err).NotTo(HaveOccurred())
		refresh("New native title")
		Expect(db.GetSession(ctx, row.ID)).To(HaveField("Title", "Manual"))
	})
})
