package promptrun

import (
	"encoding/json"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/google/uuid"

	g "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = g.Describe("launchState", func() {
	runID, sessionID := uuid.New(), uuid.New()
	parentID, rootID := uuid.New(), uuid.New()
	run := &database.PromptRun{ID: runID}
	runtime := api.Runtime{Provider: "anthropic", Mode: "cli"}
	model := api.Model{Name: "claude-opus-5-5"}

	g.It("records the launching run and the session's place in captain's tree beside the hook's sections", func() {
		admission := &database.Session{ID: sessionID, ParentSessionID: &parentID, RootSessionID: &rootID}
		current := state.State{Process: &state.Process{PID: 2887}, Lineage: &state.Lineage{Subagents: []string{"child-a"}}}

		Expect(launchState(run, admission, runtime, model)(&current)).To(Succeed())

		var ref LaunchRef
		Expect(json.Unmarshal(current.PromptSpec, &ref)).To(Succeed())
		Expect(ref).To(Equal(LaunchRef{
			RunID: runID.String(), CaptainSessionID: sessionID.String(),
			Runtime: runtime.String(), Model: "claude-opus-5-5",
		}))
		Expect(current.Lineage).To(Equal(&state.Lineage{
			ParentSessionID: parentID.String(), RootSessionID: rootID.String(), Subagents: []string{"child-a"},
		}))
		Expect(current.Process.PID).To(Equal(2887), "the hook's process section is untouched")
	})

	g.It("records a root session without a parent", func() {
		current := state.State{}
		Expect(launchState(run, &database.Session{ID: sessionID}, runtime, model)(&current)).To(Succeed())
		Expect(current.Lineage).To(Equal(&state.Lineage{}))
	})
})
