package hook

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/flanksource/captain/pkg/session/state"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const sessionID = "1949a75e-5bf6-4ece-b053-e569d76fccd9"

func claudeHookJSON(event string, extra string) string {
	return `{"session_id":"` + sessionID + `","transcript_path":"` + transcript +
		`","cwd":"/repo","hook_event_name":"` + event + `"` + extra + `}`
}

var _ = Describe("Record", func() {
	var (
		store state.Store
		self  int
		env   map[string]string
	)

	BeforeEach(func() {
		store = state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		self = os.Getpid()
		env = map[string]string{
			EnvClaudePID:        strconv.Itoa(self),
			EnvMessagingSocket:  "/tmp/claude-messaging.sock",
			EnvMessagingToken:   "token-a",
			"CMUX_SURFACE_ID":   "206ECDA4-341F-4111-99CE-0FF4921E0B26",
			"CMUX_WORKSPACE_ID": "workspace-a",
		}
	})

	record := func(event Event) state.State {
		pid, err := Record(store, Invocation{Event: event, Environment: env, ParentPID: 1})
		Expect(err).NotTo(HaveOccurred())
		Expect(pid).To(Equal(self))
		saved, err := store.Load(event.SessionID)
		Expect(err).NotTo(HaveOccurred())
		return saved
	}

	It("captures the agent process, messaging socket and cmux pane the hook inherited", func() {
		ev, err := ParseClaude([]byte(claudeHookJSON("SessionStart", `,"source":"startup"`)))
		Expect(err).NotTo(HaveOccurred())
		saved := record(ev)

		Expect(saved.Provider).To(Equal("claude"))
		Expect(saved.TranscriptPath).To(Equal(transcript))
		Expect(saved.Process.PID).To(Equal(self))
		Expect(state.Live(*saved.Process)).To(BeTrue())
		Expect(saved.Messaging).To(Equal(&state.Messaging{Socket: "/tmp/claude-messaging.sock", Token: "token-a"}))
		Expect(saved.Surface.SurfaceID).To(Equal("206ECDA4-341F-4111-99CE-0FF4921E0B26"))
		Expect(saved.Turns.LastEvent).To(Equal("SessionStart"))
		Expect(saved.EndedAt).To(BeNil())
	})

	It("counts completed turns on Stop", func() {
		ev, _ := ParseClaude([]byte(claudeHookJSON("Stop", "")))
		record(ev)
		saved := record(ev)
		Expect(saved.Turns.Count).To(Equal(2))
		Expect(saved.Turns.LastTurnAt.IsZero()).To(BeFalse())
	})

	It("drops a messaging socket the agent no longer exports", func() {
		ev, _ := ParseClaude([]byte(claudeHookJSON("Stop", "")))
		record(ev)
		delete(env, EnvMessagingToken)
		Expect(record(ev).Messaging).To(BeNil())
	})

	It("keeps the cmux tree's title for the same pane", func() {
		ev, _ := ParseClaude([]byte(claudeHookJSON("Stop", "")))
		record(ev)
		_, err := store.Update(sessionID, func(s *state.State) error {
			s.Surface.Title = "gavel-commons-db2"
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(record(ev).Surface.Title).To(Equal("gavel-commons-db2"))
	})

	It("marks the session ended and forgets its socket and waiter on SessionEnd", func() {
		ev, _ := ParseClaude([]byte(claudeHookJSON("SessionEnd", `,"reason":"logout"`)))
		saved := record(ev)
		Expect(saved.EndedAt).NotTo(BeNil())
		Expect(saved.Messaging).To(BeNil())
		Expect(saved.Waiter).To(BeNil())
	})

	It("attributes a codex event to its parent process and records the thread", func() {
		ev, err := ParseCodexNotify([]string{`{"type":"agent-turn-complete","thread-id":"thread-a","turn-id":"t1"}`})
		Expect(err).NotTo(HaveOccurred())
		pid, err := Record(store, Invocation{Event: ev, Environment: map[string]string{EnvCodexHome: "/codex"}, ParentPID: self})
		Expect(err).NotTo(HaveOccurred())
		Expect(pid).To(Equal(self))
		saved, err := store.Load("thread-a")
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Codex).To(Equal(&state.Codex{Home: "/codex", ThreadID: "thread-a"}))
		Expect(saved.Turns.Count).To(Equal(1))
	})

	It("refuses an event with no session id", func() {
		_, err := Record(store, Invocation{Event: Event{Provider: "claude", Event: "Stop"}, Environment: env})
		Expect(err).To(MatchError(ContainSubstring("no session id")))
	})

	It("refuses a CLAUDE_PID that is not a number", func() {
		env[EnvClaudePID] = "abc"
		ev, _ := ParseClaude([]byte(claudeHookJSON("Stop", "")))
		_, err := Record(store, Invocation{Event: ev, Environment: env})
		Expect(err).To(MatchError(ContainSubstring("invalid CLAUDE_PID")))
	})

	It("refuses an agent process that has exited", func() {
		exited := exec.Command("true")
		Expect(exited.Run()).To(Succeed())
		env[EnvClaudePID] = strconv.Itoa(exited.Process.Pid)
		ev, _ := ParseClaude([]byte(claudeHookJSON("Stop", "")))
		_, err := Record(store, Invocation{Event: ev, Environment: env})
		Expect(err).To(MatchError(ContainSubstring("agent process")))
	})
})

var _ = Describe("Run", func() {
	It("records state, reports the event with its PID, and keeps stdout empty", func() {
		var got Event
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			Expect(json.NewDecoder(r.Body).Decode(&got)).To(Succeed())
			w.WriteHeader(http.StatusAccepted)
		}))
		DeferCleanup(server.Close)
		store := state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		var stdout, stderr bytes.Buffer

		code := Run(Process{
			Args:  []string{"claude", "notify", "--url", server.URL},
			Stdin: strings.NewReader(claudeHookJSON("Stop", "")), Stdout: &stdout, Stderr: &stderr,
			Environment: map[string]string{EnvClaudePID: strconv.Itoa(os.Getpid())}, Store: store,
		})

		Expect(code).To(Equal(0))
		Expect(stdout.String()).To(BeEmpty())
		Expect(stderr.String()).To(BeEmpty())
		Expect(got.SessionID).To(Equal(sessionID))
		Expect(got.PID).To(Equal(os.Getpid()))
		_, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
	})

	It("still exits 0 when serve is down, reporting the failure on stderr", func() {
		store := state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		var stdout, stderr bytes.Buffer
		code := Run(Process{
			Args:  []string{"claude", "notify", "--url", "http://127.0.0.1:1"},
			Stdin: strings.NewReader(claudeHookJSON("Stop", "")), Stdout: &stdout, Stderr: &stderr,
			Environment: map[string]string{EnvClaudePID: strconv.Itoa(os.Getpid())}, Store: store,
		})
		Expect(code).To(Equal(0))
		Expect(stdout.String()).To(BeEmpty())
		Expect(stderr.String()).To(ContainSubstring("deliver hook event"))
	})

	It("passes the status line through unchanged and records its cost estimate", func() {
		store := state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		payload := `{"session_id":"` + sessionID + `","transcript_path":"` + transcript + `","cost":{"total_cost_usd":0.42}}`
		var stdout, stderr bytes.Buffer

		code := Run(Process{
			Args:  []string{"claude", "statusline", "--url", "http://127.0.0.1:1"},
			Stdin: strings.NewReader(payload), Stdout: &stdout, Stderr: &stderr, Store: store,
		})

		Expect(code).To(Equal(0))
		Expect(stdout.String()).To(Equal(payload))
		saved, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Stats.CostUSD).To(Equal(0.42))
	})

	It("rejects an unknown hook with a usage exit code", func() {
		var stderr bytes.Buffer
		Expect(Run(Process{Args: []string{"claude", "bogus"}, Stderr: &stderr, Stdout: &bytes.Buffer{}})).To(Equal(2))
		Expect(stderr.String()).To(ContainSubstring("unknown hook"))
	})
})

var _ = Describe("catalog", func() {
	It("renders every Claude hook as a quoted captain-hook command", func() {
		settings := ClaudeSettings("/opt/my tools/captain-hook", "http://localhost:9021")
		Expect(settings).To(HaveKey("Stop"))
		entry := settings["Stop"][0].Hooks[0]
		Expect(entry).To(Equal(ClaudeCommandHook{
			Type: "command", Command: `'/opt/my tools/captain-hook' claude notify --url http://localhost:9021`,
			Timeout: notifyTimeout,
		}))
	})

	It("lists each subscribed event once", func() {
		Expect(ClaudeNotifyEvents()).To(Equal([]string{"SessionStart", "UserPromptSubmit", "Stop", "SubagentStop", "SessionEnd"}))
	})

	It("renders codex's notify argv", func() {
		Expect(CodexNotify("/bin/captain-hook", "")).To(Equal([]string{"/bin/captain-hook", "codex", "notify"}))
	})
})

var _ = Describe("dependencies", func() {
	It("imports only the standard library, golang.org/x/sys and pkg/session/state", func() {
		output, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		var offenders []string
		for _, pkg := range strings.Fields(string(output)) {
			first := strings.SplitN(pkg, "/", 2)[0]
			if !strings.Contains(first, ".") || strings.HasPrefix(pkg, "golang.org/x/sys/") ||
				pkg == "github.com/flanksource/captain/pkg/session/state" ||
				pkg == "github.com/flanksource/captain/pkg/session/hook" {
				continue
			}
			offenders = append(offenders, pkg)
		}
		Expect(offenders).To(BeEmpty())
	})
})
