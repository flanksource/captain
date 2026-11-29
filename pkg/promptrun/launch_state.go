package promptrun

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/state"
)

// LaunchRef is the promptSpec a captain-launched session's state file records:
// the run that started it, so the session can be re-run or resumed from the
// spec the prompt_runs row keeps. The spec itself stays in the database; it can
// carry message history, setup environment and inline tools that a cache file
// should not copy.
type LaunchRef struct {
	RunID            string `json:"runId"`
	CaptainSessionID string `json:"captainSessionId"`
	Runtime          string `json:"runtime,omitempty"`
	Model            string `json:"model,omitempty"`
}

// launchState records in the session's state file which run launched it and
// where it sits in captain's session tree, leaving the hook-owned sections.
func launchState(run *database.PromptRun, admission *database.Session, runtime api.Runtime, model api.Model) func(*state.State) error {
	return func(s *state.State) error {
		ref, err := json.Marshal(LaunchRef{
			RunID: run.ID.String(), CaptainSessionID: admission.ID.String(),
			Runtime: runtime.String(), Model: model.Name,
		})
		if err != nil {
			return fmt.Errorf("encode launch reference: %w", err)
		}
		s.PromptSpec = ref
		if s.Lineage == nil {
			s.Lineage = &state.Lineage{}
		}
		if admission.ParentSessionID != nil {
			s.Lineage.ParentSessionID = admission.ParentSessionID.String()
		}
		if admission.RootSessionID != nil {
			s.Lineage.RootSessionID = admission.RootSessionID.String()
		}
		return nil
	}
}

// recordLaunchState writes launchState for the provider session a run bound,
// when captain-hook has already recorded that session; a run whose agent runs
// no captain-hook gets no state file.
func (r *Recorder) recordLaunchState(providerSessionID string, run *database.PromptRun, admission *database.Session) error {
	dir, err := state.DefaultDir()
	if err != nil {
		return err
	}
	if _, _, err := (state.Store{Dir: dir}).UpdateExisting(providerSessionID, launchState(run, admission, r.runtime, r.model)); err != nil {
		return fmt.Errorf("promptrun: record launch in session state: %w", err)
	}
	return nil
}
