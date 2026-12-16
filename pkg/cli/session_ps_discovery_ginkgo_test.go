package cli

import (
	"os"
	"path/filepath"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ps session discovery", func() {
	var home string
	var started time.Time
	var store state.Store
	var processes []agentProcess
	var files map[int][]string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
		GinkgoT().Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
		started = time.Date(2026, 12, 14, 8, 39, 6, 0, time.Local)
		store = state.Store{Dir: filepath.Join(home, "hooks")}
		oldStore, oldFiles := sessionDeliverer.Store, discoverOpenSessionFiles
		sessionDeliverer.Store = store
		files = make(map[int][]string)
		discoverOpenSessionFiles = func([]int) map[int][]string { return files }
		DeferCleanup(func() {
			sessionDeliverer.Store, discoverOpenSessionFiles = oldStore, oldFiles
		})
		processes = []agentProcess{{Source: "claude", PID: 101, StartedAt: &started, CWD: home, Command: "claude"}}
	})

	hook := func(id string, captured state.State) {
		_, err := store.Update(id, func(current *state.State) error {
			*current = captured
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
	}
	write := func(path, data string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(data), 0o600)).To(Succeed())
	}

	It("binds the live hook before inherited IDs and keeps its transcript and pane", func() {
		path := filepath.Join(home, "live.jsonl")
		write(path, "{}")
		hook("live", state.State{Provider: "claude", TranscriptPath: path,
			Process: &state.Process{PID: 101, StartedAt: started.Add(time.Millisecond)},
			Surface: &state.Surface{SurfaceID: "pane"}, Title: "Live task"})
		processes[0].Environment = map[string]string{"CLAUDE_CODE_SESSION_ID": "inherited"}
		Expect(enrichProcessesFromOS(processes)).To(Succeed())
		p := processes[0]
		Expect(p.Title).To(Equal("Live task"))
		Expect([]string{p.SessionID, p.SessionFile}).To(Equal([]string{"live", path}))
		Expect(p.Surface).To(HaveField("SurfaceID", "pane"))
		Expect(p.LastActivity).NotTo(BeNil())
	})

	It("uses Claude's native PID record when hooks are stale, ended or from another provider", func() {
		hook("stale", state.State{Provider: "claude", Process: &state.Process{PID: 101, StartedAt: started.Add(-time.Hour)}})
		hook("ended", state.State{Provider: "claude", Process: &state.Process{PID: 101, StartedAt: started}, EndedAt: &started})
		hook("foreign", state.State{Provider: "codex", Process: &state.Process{PID: 101, StartedAt: started}})
		write(filepath.Join(home, ".claude", "sessions", "101.json"),
			`{"pid":101,"procStart":"Mon Dec 14 08:39:06 2026","sessionId":"native","name":"Named task"}`)
		Expect(enrichProcessesFromOS(processes)).To(Succeed())
		Expect(processes[0].SessionID).To(Equal("native"))
		Expect(processes[0].Title).To(Equal("Named task"))
	})

	It("rejects stale native files and cross-provider session IDs", func() {
		write(filepath.Join(home, ".claude", "sessions", "101.json"),
			`{"pid":101,"procStart":"Mon Dec 14 07:39:06 2026","sessionId":"old"}`)
		processes[0].Environment = map[string]string{"CODEX_THREAD_ID": "foreign"}
		Expect(enrichProcessesFromOS(processes)).To(Succeed())
		Expect(processes[0].SessionID).To(BeEmpty())
	})

	It("looks up a declared Claude session only in its process's config directory", func() {
		config := filepath.Join(home, "custom")
		processes[0].Environment = map[string]string{"CLAUDE_CONFIG_DIR": config, "CLAUDE_CODE_SESSION_ID": "declared"}
		write(filepath.Join(home, ".claude", "projects", "other", "declared.jsonl"), "{}")
		path := filepath.Join(config, "projects", "project", "declared.jsonl")
		write(path, "{}")
		Expect(enrichProcessesFromOS(processes)).To(Succeed())
		Expect(processes[0].SessionFile).To(Equal(path))
	})

	It("keeps Codex hook identity when a different rollout is open", func() {
		processes[0].Source = "codex"
		hook("current", state.State{Provider: "codex", Process: &state.Process{PID: 101, StartedAt: started}})
		write(filepath.Join(home, ".codex", "session_index.jsonl"), `{"id":"current","thread_name":"Current task"}`)
		path := filepath.Join(home, ".codex", "sessions", "rollout-other.jsonl")
		write(path, "{}")
		files[101] = []string{path}
		Expect(enrichProcessesFromOS(processes)).To(Succeed())
		Expect(processes[0].SessionID).To(Equal("current"))
		Expect(processes[0].SessionFile).To(BeEmpty())
		Expect(processes[0].Title).To(Equal("Current task"))
	})

	It("matches a single Codex startup rollout by directory and rejects ambiguous candidates", func() {
		processes[0].Source = "codex"
		processes[0].CWD = "/work/example"
		dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "14")
		write(filepath.Join(home, ".codex", "session_index.jsonl"), `{"id":"first","thread_name":"Profile SQL Server loading"}`)
		for _, id := range []string{"first", "second"} {
			path := filepath.Join(dir, "rollout-2026-12-14T08-39-08-"+id+".jsonl")
			write(path, `{"timestamp":"`+started.Add(2*time.Second).Format(time.RFC3339)+`","type":"session_meta","payload":{"id":"`+id+`","cwd":"/work/example","originator":"codex-tui"}}`)
			sample := []agentProcess{processes[0]}
			Expect(enrichProcessesFromOS(sample)).To(Succeed())
			if id == "first" {
				Expect(sample[0].Title).To(Equal("Profile SQL Server loading"))
				Expect(sample[0].SessionID).To(Equal(id))
				Expect(sample[0].SessionFile).To(Equal(path))
			} else {
				Expect(sample[0].SessionID).To(BeEmpty())
			}
		}
	})

	It("counts a session's usage once without collapsing unresolved PIDs or different providers", func() {
		records := []SessionRecord{
			{Source: "claude", Live: &SessionLiveWire{PID: 101, SessionID: "same"}, CostUSD: 12, Tokens: &SessionTokensWire{TotalTokens: 100}},
			{Source: "claude", Live: &SessionLiveWire{PID: 102, SessionID: "same"}, CostUSD: 12, Tokens: &SessionTokensWire{TotalTokens: 100}},
			{Source: "codex", Live: &SessionLiveWire{PID: 103, SessionID: "same"}, CostUSD: 3},
			{Source: "codex", Live: &SessionLiveWire{PID: 104}},
			{Source: "codex", Live: &SessionLiveWire{PID: 105}},
		}
		summary := summarizeSessionDashboard(distinctPSRecords(records))
		Expect(summary.TotalSessions).To(Equal(4))
		Expect(summary.TotalTokens).To(Equal(100))
		Expect(summary.CostUSD).To(Equal(15.0))
	})

	It("prefers explicit names and resolved titles over pane names and slugs", func() {
		row := PSRow{SessionRecord{Title: "Real title", Slug: "slug", Live: &SessionLiveWire{Surface: &CmuxSurface{Title: "pane"}}}}
		Expect(psTitle(row)).To(Equal("Real title"))
		row.Name = "My rename"
		Expect(psTitle(row)).To(Equal("Real title"))
		row.Title = ""
		Expect(psTitle(row)).To(Equal("My rename"))
	})
})
