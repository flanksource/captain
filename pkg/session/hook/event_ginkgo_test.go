package hook

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const transcript = "/Users/x/.claude/projects/-repo/abc123.jsonl"

var _ = Describe("ParseClaude", func() {
	It("maps a SessionStart payload, using source as the detail", func() {
		ev, err := ParseClaude([]byte(`{"session_id":"abc123","transcript_path":"` + transcript +
			`","cwd":"/repo","hook_event_name":"SessionStart","source":"startup"}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(ev).To(Equal(Event{
			Provider: "claude", Event: "SessionStart", SessionID: "abc123",
			TranscriptPath: transcript, CWD: "/repo", Detail: "startup",
		}))
	})

	It("uses the SessionEnd reason as the detail", func() {
		ev, err := ParseClaude([]byte(`{"session_id":"abc123","hook_event_name":"SessionEnd","reason":"logout"}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(ev.Detail).To(Equal("logout"))
	})

	DescribeTable("rejects malformed payloads",
		func(payload string) {
			_, err := ParseClaude([]byte(payload))
			Expect(err).To(HaveOccurred())
		},
		Entry("no hook_event_name", `{"session_id":"abc123"}`),
		Entry("not JSON", `not json`),
	)
})

var _ = Describe("ParseClaudeStatusLine", func() {
	It("captures the cumulative CLI cost estimate", func() {
		ev, err := ParseClaudeStatusLine([]byte(`{"session_id":" abc123 ","transcript_path":"` + transcript +
			`","cwd":"/repo","cost":{"total_cost_usd":1.25}}`))
		Expect(err).NotTo(HaveOccurred())
		Expect(ev.Event).To(Equal(ClaudeEventStatusLine))
		Expect(ev.SessionID).To(Equal("abc123"))
		Expect(*ev.ClaudeCLICostUSD).To(Equal(1.25))
	})

	DescribeTable("rejects payloads missing what the estimate needs",
		func(payload string) {
			_, err := ParseClaudeStatusLine([]byte(payload))
			Expect(err).To(HaveOccurred())
		},
		Entry("no session", `{"transcript_path":"/p.jsonl","cost":{"total_cost_usd":1}}`),
		Entry("no transcript", `{"session_id":"abc","cost":{"total_cost_usd":1}}`),
		Entry("no cost", `{"session_id":"abc","transcript_path":"/p.jsonl"}`),
		Entry("negative cost", `{"session_id":"abc","transcript_path":"/p.jsonl","cost":{"total_cost_usd":-1}}`),
	)
})

var _ = Describe("ParseCodexNotify", func() {
	It("maps codex-rs legacy_notify's final argv argument", func() {
		payload := `{"type":"agent-turn-complete","thread-id":"0195c1de-4ab8-7000-8000-0123456789ab",` +
			`"turn-id":"turn-1","cwd":"/repo","input-messages":["hi"],"last-assistant-message":"done"}`
		ev, err := ParseCodexNotify([]string{"--url", "http://x", payload})
		Expect(err).NotTo(HaveOccurred())
		Expect(ev).To(Equal(Event{
			Provider: "codex", Event: CodexEventTurnComplete,
			SessionID: "0195c1de-4ab8-7000-8000-0123456789ab", CWD: "/repo", Detail: "turn-1",
		}))
	})

	It("rejects a missing payload argument", func() {
		_, err := ParseCodexNotify(nil)
		Expect(err).To(HaveOccurred())
	})

	It("rejects a payload without a type", func() {
		_, err := ParseCodexNotify([]string{`{}`})
		Expect(err).To(HaveOccurred())
	})
})

var _ = Describe("ServeURL", func() {
	It("uses the default port when serve has exported no URL", func() {
		GinkgoT().Setenv(ServeURLEnv, "")
		Expect(ServeURL()).To(Equal(DefaultServeURL))
	})

	It("uses the URL captain serve exported", func() {
		GinkgoT().Setenv(ServeURLEnv, "http://localhost:9999")
		Expect(ServeURL()).To(Equal("http://localhost:9999"))
	})
})

var _ = Describe("Post", func() {
	ev := Event{Provider: "claude", Event: "Stop", SessionID: "abc123", TranscriptPath: "/p.jsonl", PID: 2887}

	It("posts the event to the provider's hook route", func() {
		var gotPath string
		var got Event
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			Expect(json.NewDecoder(r.Body).Decode(&got)).To(Succeed())
			w.WriteHeader(http.StatusAccepted)
		}))
		DeferCleanup(server.Close)

		Expect(Post(GinkgoT().Context(), server.URL, ev)).To(Succeed())
		Expect(gotPath).To(Equal("/api/captain/hooks/claude"))
		Expect(got).To(Equal(ev))
	})

	It("treats a non-2xx answer as an error", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "nope", http.StatusServiceUnavailable)
		}))
		DeferCleanup(server.Close)
		Expect(Post(GinkgoT().Context(), server.URL, ev)).To(MatchError(ContainSubstring("503")))
	})

	It("treats an unreachable server as an error", func() {
		Expect(Post(GinkgoT().Context(), "http://127.0.0.1:1", ev)).To(HaveOccurred())
	})
})
