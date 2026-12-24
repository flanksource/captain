package claudeagent

import (
	"context"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Claude Agent session control", func() {
	const fakeSessionID = "fake-sess"

	It("serves the session's control socket so another process can steer the running turn", func() {
		withFakeAgentProcessEnv(GinkgoT(), map[string]string{fakeServerEnv: "1", fakeModeEnv: "steer-folded"})
		p, err := New(ai.Config{Model: api.Model{Name: "claude-sonnet-5"}})
		Expect(err).NotTo(HaveOccurred())
		dir, err := state.DefaultDir()
		Expect(err).NotTo(HaveOccurred())
		store := state.Store{Dir: dir}

		events, err := p.ExecuteStream(context.Background(), ai.Request{Prompt: api.Prompt{User: "first"}})
		Expect(err).NotTo(HaveOccurred())
		Eventually(events).Should(Receive(HaveField("Kind", ai.EventText)))
		var client control.Client
		Eventually(func() error {
			client, err = control.Discover(store, fakeSessionID)
			return err
		}).Should(Succeed())
		for _, text := range []string{"second", "third"} {
			Expect(client.Message(context.Background(), text)).To(Succeed())
		}

		var results []ai.Event
		Eventually(func() []ai.Event {
			for {
				select {
				case event, open := <-events:
					if !open {
						return results
					}
					if event.Kind == ai.EventResult {
						results = append(results, event)
					}
				default:
					return nil
				}
			}
		}, 5*time.Second).Should(HaveLen(1), "the steered prompts fold into the running turn's one result")
		Expect(results[0].Input).To(HaveKeyWithValue("result", "folded prompts complete"))

		Expect(p.Close()).To(Succeed())
		saved, err := store.Load(fakeSessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Control).To(BeNil(), "closing the provider withdraws its socket")
	})
})
