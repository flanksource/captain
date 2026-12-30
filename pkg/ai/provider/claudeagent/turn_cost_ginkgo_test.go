package claudeagent

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/ai"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Claude turn cost", func() {
	var provider *Provider
	begin := func() *turnState {
		turn := &turnState{
			inbox: make(chan ai.Event, 16), term: make(chan struct{}), quit: make(chan struct{}),
			ctx: context.Background(), unsettled: map[string]bool{},
		}
		provider.setActive(turn)
		return turn
	}
	settle := func(runningTotal float64) {
		provider.onNotification(notifyTurnDone, json.RawMessage(fmt.Sprintf(`{"success":true,"cost_usd":%g,"usage":{"input_tokens":10,"output_tokens":5}}`, runningTotal)))
	}
	idle := func(turn *turnState) (events []ai.Event) {
		provider.onNotification(notifySessionState, json.RawMessage(`{"state":"idle"}`))
		for len(turn.inbox) > 0 {
			events = append(events, <-turn.inbox)
		}
		return events
	}
	costs := func(usd float64) OmegaMatcher {
		return ConsistOf(And(
			HaveField("CostUSD", BeNumerically("~", usd, 1e-9)),
			HaveField("Input", HaveKeyWithValue("total_cost_usd", BeNumerically("~", usd, 1e-9))),
		))
	}

	BeforeEach(func() {
		provider = &Provider{baseCtx: context.Background(), model: "claude-sonnet-5"}
	})

	It("is the turn's own, not the live session's running total", func() {
		first := begin()
		settle(0.01)
		settle(0.03)
		Expect(idle(first)).To(costs(0.03))
		second := begin()
		settle(0.05)
		Expect(idle(second)).To(costs(0.02))
	})

	It("carries an interrupted turn's cost, which nothing reported, into the next result", func() {
		interrupted := begin()
		interrupted.interrupting.Store(true)
		settle(0.01)
		Expect(idle(interrupted)).To(BeEmpty())
		next := begin()
		settle(0.03)
		Expect(idle(next)).To(costs(0.03))
	})
})
