package session

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = ginkgo.Describe("Codex session title", func() {
	const rollout = `{"timestamp":"2026-12-14T08:39:08Z","type":"session_meta","payload":{"id":"example-thread","cwd":"/repo"}}
{"timestamp":"2026-12-14T08:39:12Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Measure how long this page takes to load"}]}}
`
	var path, index string

	ginkgo.BeforeEach(func() {
		home := ginkgo.GinkgoT().TempDir()
		ginkgo.GinkgoT().Setenv("CODEX_HOME", home)
		path = filepath.Join(home, "sessions", "2026", "12", "14", "rollout-example.jsonl")
		index = filepath.Join(home, "session_index.jsonl")
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(rollout), 0o600)).To(Succeed())
	})

	ginkgo.It("uses the latest matching thread name for both full and incremental reads", func() {
		const names = `{"id":"example-thread","thread_name":"First title"}
{"id":"example-thread","thread_name":"Profile page loading"}
{"id":"another-thread","thread_name":"Separate task"}
`
		parser := history.NewCodexParser()
		accumulator := NewCodexAccumulator(path)
		for _, line := range strings.Split(strings.TrimSpace(rollout), "\n") {
			uses := parser.ConsumeLine(line)
			accumulator.Add(parser.SessionInfo(), uses)
		}
		Expect(accumulator.Project(parser.Snapshot()).Title).To(Equal("Measure how long this page takes to load"))
		Expect(os.WriteFile(index, []byte(names), 0o600)).To(Succeed())
		full, err := BuildCodexFile(path)
		Expect(err).NotTo(HaveOccurred())
		for _, s := range []*Session{full, accumulator.Project(parser.Snapshot())} {
			Expect(s.Title).To(Equal("Profile page loading"))
			Expect(s.InitialPrompt).To(Equal("Measure how long this page takes to load"))
		}
		Expect(os.WriteFile(index, []byte(`{"id":"example-thread","thread_name":"Renamed thread"}`), 0o600)).To(Succeed())
		Expect(accumulator.Project(parser.Snapshot()).Title).To(Equal("Renamed thread"))
	})

	ginkgo.It("keeps the prompt-derived title when the index has no matching name", func() {
		Expect(os.WriteFile(index, []byte(`{"id":"other-thread","thread_name":"Other title"}`), 0o600)).To(Succeed())
		s, err := BuildCodexFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Title).To(Equal("Measure how long this page takes to load"))
	})
})
