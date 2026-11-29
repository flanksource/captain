package hook

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/session/state"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("wait", func() {
	var store state.Store

	BeforeEach(func() {
		store = state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	waitFor := func(timeout time.Duration) (int, *bytes.Buffer) {
		var stderr bytes.Buffer
		code := Run(Process{
			Args:  []string{"claude", "wait"},
			Stdin: strings.NewReader(claudeHookJSON("Stop", "")), Stdout: &bytes.Buffer{}, Stderr: &stderr,
			Environment: map[string]string{EnvClaudePID: strconv.Itoa(os.Getpid())}, Store: store,
			WaitTimeout: timeout, PollInterval: 5 * time.Millisecond,
		})
		return code, &stderr
	}

	It("wakes the agent with exit 2 and the framed message on stderr when one arrives", func() {
		go func() {
			defer GinkgoRecover()
			Eventually(func() *state.Waiter {
				saved, _ := store.Load(sessionID)
				return saved.Waiter
			}).ShouldNot(BeNil())
			_, err := store.Enqueue(sessionID, state.Message{From: "gavel", Text: "fix the review comment"})
			Expect(err).NotTo(HaveOccurred())
		}()

		code, stderr := waitFor(5 * time.Second)

		Expect(code).To(Equal(2))
		Expect(stderr.String()).To(ContainSubstring("fix the review comment"))
		Expect(MessageIDs(stderr.String())).To(HaveLen(1))
		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages[0].State).To(Equal(state.MessageRead), "asyncRewake stderr reaches the model")
		Expect(messages[0].Delivery.Channel).To(Equal(state.ChannelWaiter))
		saved, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Waiter).To(BeNil(), "a waiter that has fired is no longer a wake path")
	})

	It("disarms and exits 0 at its deadline with nothing queued", func() {
		code, _ := waitFor(20 * time.Millisecond)
		Expect(code).To(Equal(0))
		saved, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Waiter).To(BeNil())
	})

	It("steps aside for a newer waiter without clearing its record", func() {
		go func() {
			defer GinkgoRecover()
			Eventually(func() *state.Waiter {
				saved, _ := store.Load(sessionID)
				return saved.Waiter
			}).ShouldNot(BeNil())
			_, err := store.Update(sessionID, func(s *state.State) error {
				s.Waiter = &state.Waiter{PID: 1, ArmedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
		}()

		code, stderr := waitFor(5 * time.Second)

		Expect(code).To(Equal(0))
		Expect(stderr.String()).To(ContainSubstring(waitSupersededLog))
		saved, err := store.Load(sessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Waiter.PID).To(Equal(1))
	})

	It("delivers what fits the output limit and leaves the rest queued", func() {
		big := strings.Repeat("x", OutputLimit/2)
		for range 3 {
			_, err := store.Enqueue(sessionID, state.Message{From: "gavel", Text: big})
			Expect(err).NotTo(HaveOccurred())
		}

		code, stderr := waitFor(5 * time.Second)

		Expect(code).To(Equal(2))
		Expect(MessageIDs(stderr.String())).To(HaveLen(1))
		messages, err := store.Messages(sessionID)
		Expect(err).NotTo(HaveOccurred())
		states := []state.MessageState{messages[0].State, messages[1].State, messages[2].State}
		Expect(states).To(Equal([]state.MessageState{state.MessageRead, state.MessageQueued, state.MessageQueued}))
	})
})
