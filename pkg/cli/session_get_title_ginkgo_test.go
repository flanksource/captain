package cli

import (
	"os"
	"path/filepath"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("session get title", func() {
	It("replaces a stored prompt preview with the Codex thread title in both projections", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("CODEX_HOME", home)
		path := filepath.Join(home, "sessions", "rollout-example.jsonl")
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		const rollout = `{"timestamp":"2026-12-14T08:39:08Z","type":"session_meta","payload":{"id":"example-thread","cwd":"/repo"}}
{"timestamp":"2026-12-14T08:39:12Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Profile this page"}]}}
`
		Expect(os.WriteFile(path, []byte(rollout), 0o600)).To(Succeed())
		const index = `{"id":"example-thread","thread_name":"Page performance"}`
		Expect(os.WriteFile(filepath.Join(home, "session_index.jsonl"), []byte(index), 0o600)).To(Succeed())
		providerID, prompt := "example-thread", "Profile this page"
		store := &sessionGetOverviewStore{identity: []database.SessionOverview{{
			ID: uuid.New(), Source: "codex", ProviderSessionID: &providerID, HistoryFile: &path,
			Title: &prompt, InitialPrompt: &prompt,
		}}}
		result, err := runSessionGet(ctx, store, SessionGetOptions{ID: providerID})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Sessions).To(HaveLen(1))
		item := result.Sessions[0]
		Expect(item.DetailAvailable).To(BeTrue())
		Expect([]string{item.Summary.Title, item.Detail.Title}).To(Equal([]string{"Page performance", "Page performance"}))
		Expect(item.Pretty().String()).To(ContainSubstring("Title: Page performance"))
	})

	DescribeTable("shows the title in terminal output", func(available bool) {
		item := SessionGetItem{DetailAvailable: available, Summary: SessionRecord{Title: "Review changes"},
			Detail: &session.Session{Title: "Review changes"}}
		Expect(item.Pretty().String()).To(ContainSubstring("Title: Review changes"))
	},
		Entry("with a transcript", true),
		Entry("without a transcript", false),
	)
})
