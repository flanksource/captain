package provider

import (
	"context"
	"errors"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex app-server session control", func() {
	const steered = "also cover the acme migration"
	ctx := context.Background()

	var (
		c    *CodexAppServer
		sent func(string) map[string]any
	)
	BeforeEach(func() {
		var err error
		c, err = NewCodexAppServer(ai.Config{Model: api.Model{Name: "gpt-5.6"}})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(c.Close)
		sent = codexWire(c)
	})

	running := func() {
		ts := &turnState{started: make(chan struct{}), terminal: make(chan struct{})}
		ts.setIDs("thread-1", "turn-1")
		c.setActive(ts)
	}

	It("steers into the running turn with turn/steer naming the turn it expects", func() {
		running()

		Expect(c.Steer(ctx, ai.Request{Prompt: api.Prompt{User: steered}})).To(Succeed())

		Expect(sent("turn/steer")).To(Equal(map[string]any{
			"threadId": "thread-1", "expectedTurnId": "turn-1",
			"input": []any{map[string]any{"type": "text", "text": steered}},
		}))
	})

	It("reports a thread between turns as having no active turn", func() {
		err := c.Steer(ctx, ai.Request{Prompt: api.Prompt{User: steered}})
		Expect(errors.Is(err, api.ErrNoActiveTurn)).To(BeTrue(), "got %v", err)
	})

	It("serves the thread's control socket once the thread starts, so another process can steer it", func() {
		_, err := c.startThread(ctx, ai.Request{Prompt: api.Prompt{User: "inspect"}})
		Expect(err).NotTo(HaveOccurred())
		running()
		dir, err := state.DefaultDir()
		Expect(err).NotTo(HaveOccurred())

		client, err := control.Discover(state.Store{Dir: dir}, "thread-1")
		Expect(err).NotTo(HaveOccurred())
		Expect(client.Message(ctx, steered)).To(Succeed())

		Expect(sent("turn/steer")).To(HaveKeyWithValue("input", []any{map[string]any{"type": "text", "text": steered}}))
	})
})
