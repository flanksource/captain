package hook

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/flanksource/captain/pkg/session/state"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("FormatMessages", func() {
	It("frames each message with its id and sender so ingest can match it", func() {
		text := FormatMessages([]state.Message{
			{ID: "0001", From: "gavel", Text: "fix the review comment"},
			{ID: "0002", From: "captain", Text: "and rebase", ReplyTo: "0001"},
		})
		Expect(text).To(ContainSubstring(`<captain-message id="0001" from="gavel">` + "\nfix the review comment\n</captain-message>"))
		Expect(text).To(ContainSubstring(`<captain-message id="0002" from="captain" reply-to="0001">`))
		Expect(strings.Index(text, "0001") < strings.Index(text, "0002")).To(BeTrue())
	})

	It("escapes attribute values so a sender cannot break the frame", func() {
		text := FormatMessages([]state.Message{{ID: "0001", From: `x" evil="1`, Text: "hi"}})
		Expect(text).To(ContainSubstring(`from="x&#34; evil=&#34;1"`))
	})
})

var _ = Describe("MessageIDs", func() {
	It("finds every framed message id in text an agent saw", func() {
		text := FormatMessages([]state.Message{{ID: "0001", From: "a", Text: "x"}, {ID: "0002", From: "b", Text: "y"}})
		Expect(MessageIDs("prefix " + text)).To(Equal([]string{"0001", "0002"}))
	})

	It("finds none in ordinary text", func() {
		Expect(MessageIDs("no frames here")).To(BeEmpty())
	})
})

var _ = Describe("pending messages on prompt submit", func() {
	var store state.Store

	BeforeEach(func() {
		store = state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	run := func(event string) (string, int) {
		var stdout, stderr bytes.Buffer
		code := Run(Process{
			Args:  []string{"claude", "notify", "--url", "http://127.0.0.1:1"},
			Stdin: strings.NewReader(claudeHookJSON(event, "")), Stdout: &stdout, Stderr: &stderr,
			Environment: map[string]string{EnvClaudePID: strconv.Itoa(os.Getpid())}, Store: store,
		})
		return stdout.String(), code
	}

	DescribeTable("injects queued messages as additional context and claims them",
		func(event string) {
			queued, err := store.Enqueue(sessionID, state.Message{From: "gavel", Text: "fix the review comment"})
			Expect(err).NotTo(HaveOccurred())

			stdout, code := run(event)

			Expect(code).To(Equal(0))
			var output struct {
				HookSpecificOutput struct {
					HookEventName     string `json:"hookEventName"`
					AdditionalContext string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			Expect(json.Unmarshal([]byte(stdout), &output)).To(Succeed(), stdout)
			Expect(output.HookSpecificOutput.HookEventName).To(Equal(event))
			Expect(MessageIDs(output.HookSpecificOutput.AdditionalContext)).To(Equal([]string{queued.ID}))

			messages, err := store.Messages(sessionID)
			Expect(err).NotTo(HaveOccurred())
			Expect(messages[0].State).To(Equal(state.MessageRead), "additionalContext reaches the model")
			Expect(messages[0].Delivery.Channel).To(Equal(state.ChannelHookContext))
		},
		Entry("UserPromptSubmit", "UserPromptSubmit"),
		Entry("SessionStart", "SessionStart"),
	)

	It("prints nothing when the inbox is empty", func() {
		stdout, code := run("UserPromptSubmit")
		Expect(code).To(Equal(0))
		Expect(stdout).To(BeEmpty())
	})

	It("leaves messages queued on events that cannot carry context", func() {
		_, err := store.Enqueue(sessionID, state.Message{From: "gavel", Text: "wait for me"})
		Expect(err).NotTo(HaveOccurred())
		stdout, _ := run("Stop")
		Expect(stdout).To(BeEmpty())
		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages[0].State).To(Equal(state.MessageQueued))
	})
})
