package deliver

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// steerRecorder is a running agent that records what was steered into it.
type steerRecorder struct {
	mu      sync.Mutex
	steered []string
	err     error
}

func (a *steerRecorder) Steer(_ context.Context, req api.Spec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err == nil {
		a.steered = append(a.steered, req.Prompt.User)
	}
	return a.err
}

func (a *steerRecorder) Interrupt(context.Context) error { return nil }

var _ = Describe("Deliver to a session captain runs itself", func() {
	ctx := context.Background()
	target := Target{Source: "codex", SessionID: codexThreadID}
	var (
		store state.Store
		agent *steerRecorder
	)

	BeforeEach(func() {
		store = state.Store{Dir: filepath.Join(shortTempDir(), "session")}
		agent = &steerRecorder{}
		server := control.NewServer(agent)
		server.Dir = store.Dir
		DeferCleanup(server.Close)
		Expect(server.Bind(codexThreadID)).To(Succeed())
	})

	It("steers the message into the running turn over the control socket", func() {
		result, err := Deliverer{Store: store}.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(Result{Channel: ChannelControl, Status: StatusSent}))
		Expect(agent.steered).To(Equal([]string{threadText}))
		messages, err := store.Messages(codexThreadID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages).To(BeEmpty(), "no hook drains the inbox of a session without captain-hook")
	})

	It("passes over a session between turns, saying why", func() {
		agent.err = fmt.Errorf("codex app-server: %w to steer", api.ErrNoActiveTurn)
		codexCalls := 0
		deliverer := Deliverer{Store: store, Codex: func(context.Context, string, ...string) error {
			codexCalls++
			return nil
		}}

		result, err := deliverer.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelCodexQueue), "the thread's queue takes it for the next turn")
		Expect(codexCalls).To(Equal(1))
		Expect(result.Attempts).To(HaveLen(1))
		Expect(result.Attempts[0].Channel).To(Equal(ChannelControl))
		Expect(result.Attempts[0].Error).To(ContainSubstring("no active turn"))
	})

	It("fails loudly when the running turn refuses the message", func() {
		agent.err = errors.New("codex app-server steer failed: turn mismatch")

		_, err := Deliverer{Store: store}.Deliver(ctx, target, threadText)

		Expect(err).To(MatchError(ContainSubstring("turn mismatch")))
	})
})
