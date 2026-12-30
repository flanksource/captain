package provider

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/ai"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Codex turn usage", func() {
	var client *CodexAppServer
	usage := func(turnID string, total, last int) {
		client.handleNotification("thread/tokenUsage/updated", json.RawMessage(fmt.Sprintf(
			`{"threadId":"thread-1","turnId":%q,"tokenUsage":{"total":{"inputTokens":%d,"cachedInputTokens":%d,"outputTokens":%d},"last":{"inputTokens":%d,"cachedInputTokens":%d,"outputTokens":%d}}}`,
			turnID, total*3, total, total, last*3, last, last)))
	}
	begin := func(turnID string) *turnState {
		turn := &turnState{
			ch: make(chan ai.Event, 16), usage: &ai.Usage{}, model: "gpt-5", streamed: map[string]string{},
			toolOutput: map[string]string{}, terminal: make(chan struct{}), started: make(chan struct{}),
		}
		client.setActive(turn)
		if turnID != "" {
			turn.setIDs("thread-1", turnID)
		}
		return turn
	}
	end := func(turn *turnState, status string) []ai.Event {
		_, turnID := turn.ids()
		client.handleNotification("turn/completed", json.RawMessage(fmt.Sprintf(`{"threadId":"thread-1","turn":{"id":%q,"status":%q}}`, turnID, status)))
		return drainEvents(turn)
	}
	spent := func(n int) *ai.Usage { return &ai.Usage{InputTokens: n * 2, CacheReadTokens: n, OutputTokens: n} }

	BeforeEach(func() {
		client, _ = activeGinkgoTurn()
	})

	It("is the turn's own, not the thread's running total", func() {
		first := begin("turn-1")
		usage("turn-1", 10, 10)
		usage("turn-1", 30, 20)
		Expect(end(first, "completed")).To(ConsistOf(HaveField("Usage", spent(30))))

		second := begin("turn-2")
		usage("turn-2", 35, 5)
		Expect(end(second, "completed")).To(ConsistOf(HaveField("Usage", spent(5))))
	})

	It("carries an interrupted turn's usage, which nothing reported, into the next result", func() {
		interrupted := begin("turn-1")
		usage("turn-1", 10, 10)
		Expect(end(interrupted, "interrupted")).To(BeEmpty())

		next := begin("turn-2")
		usage("turn-2", 14, 4)
		Expect(end(next, "completed")).To(ConsistOf(HaveField("Usage", spent(14))))
	})

	It("leaves out what a resumed thread used before", func() {
		resumed := begin("")
		usage("turn-old", 100, 7)
		resumed.setIDs("thread-1", "turn-new")
		usage("turn-new", 103, 3)
		Expect(end(resumed, "completed")).To(ConsistOf(HaveField("Usage", spent(3))))
	})

	It("leaves it out too when the resumed thread does not replay its usage", func() {
		resumed := begin("turn-new")
		usage("turn-new", 103, 3)
		usage("turn-new", 105, 2)
		Expect(end(resumed, "completed")).To(ConsistOf(HaveField("Usage", spent(5))))
	})
})
