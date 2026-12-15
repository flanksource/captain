package process

import (
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("process identity", func() {
	var home string
	var paths []string
	var agent Agent
	var resolver Resolver
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		paths = nil
		started := time.Date(2026, 12, 14, 8, 39, 6, 0, time.Local)
		agent = Agent{Source: "claude", PID: 4242, StartedAt: &started, CWD: "/work/example", Environment: map[string]string{"CLAUDE_CONFIG_DIR": home, "CODEX_HOME": home}}
		resolver = Resolver{Monitor: true, Store: state.Store{Dir: filepath.Join(home, "hooks")}, OpenFiles: func([]int) map[int][]string { return map[int][]string{agent.PID: paths} }}
	})
	write := func(path, body string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(body), 0600)).To(Succeed())
		paths = append(paths, path)
	}
	resolve := func() Identity {
		ids, err := resolver.Resolve([]Agent{agent})
		Expect(err).NotTo(HaveOccurred())
		return ids[0]
	}
	It("resolves a custom Claude home's subagent to its parent and rejects conflicting roots", func() {
		project := filepath.Join(home, "projects", "-work-example")
		write(filepath.Join(home, "foreign", "projects", "-work-example", "foreign.jsonl"), "{}")
		write(filepath.Join(project, "main", "subagents", "agent-child.jsonl"), "{}")
		Expect(resolve().SessionID).To(Equal("main"))
		write(filepath.Join(project, "other.jsonl"), "{}")
		Expect(resolve().SessionID).To(BeEmpty())
	})
	It("rejects a lone historical Claude transcript that predates the process", func() {
		path := filepath.Join(home, "projects", "-work-example", "historical.jsonl")
		write(path, "{}")
		paths = nil
		before := agent.StartedAt.Add(-time.Hour)
		Expect(os.Chtimes(path, before, before)).To(Succeed())
		Expect(resolve().SessionID).To(BeEmpty())
	})

	It("ignores foreign Codex files and refuses two open roots", func() {
		agent.Source = "codex"
		for _, id := range []string{"first", "second"} {
			write(filepath.Join(home, "sessions", "rollout-"+id+".jsonl"), `{"type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/example"}}`)
			if id == "first" {
				Expect(resolve().SessionID).To(Equal(id))
			}
		}
		Expect(resolve().SessionID).To(BeEmpty())
		paths = paths[:0]
		write(filepath.Join(home, "other", "rollout-foreign.jsonl"), `{"type":"session_meta","payload":{"id":"foreign","cwd":"/work/example"}}`)
		Expect(resolve().SessionID).To(BeEmpty())
	})
	It("reconsiders startup evidence after a second candidate appears and after PID reuse", func() {
		agent.Source = "codex"
		for _, id := range []string{"first", "second"} {
			write(filepath.Join(home, "sessions", "2026", "12", "14", "rollout-2026-12-14T08-39-08-"+id+".jsonl"), `{"type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/example"}}`)
			paths = nil
			if id == "first" {
				Expect(resolve().SessionID).To(Equal(id))
				original := agent.StartedAt
				later := original.Add(time.Minute)
				agent.StartedAt = &later
				Expect(resolve().SessionID).To(BeEmpty())
				agent.StartedAt = original
				Expect(resolve().SessionID).To(Equal(id))
			}
		}
		Expect(resolve().SessionID).To(BeEmpty())
	})
})
