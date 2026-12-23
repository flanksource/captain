// Specs for a run whose resolved sandbox runs it whole in an environment of its own: promptrun
// hands the run to the sandbox's RemoteRunner and files what the runner relays back.
package promptrun_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/monitor"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/google/uuid"
)

// wholeRunSandbox stands in for a sandbox that runs whole runs: run plays the environment's side,
// and the sandbox keeps the input it was handed.
type wholeRunSandbox struct {
	closed int
	in     promptrun.Input
	run    func(ctx context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error)
}

func (s *wholeRunSandbox) Kind() api.SandboxKind { return api.SandboxSubstrate }
func (s *wholeRunSandbox) Prepare(context.Context, *api.Spec) (*api.SandboxSession, error) {
	Fail("a whole run is handed over, not prepared here")
	return nil, nil
}
func (s *wholeRunSandbox) Close() error              { s.closed++; return nil }
func (s *wholeRunSandbox) IsolatesWorkspace() bool   { return true }
func (s *wholeRunSandbox) ProvidesEgressProxy() bool { return true }
func (s *wholeRunSandbox) RunRemote(ctx context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
	s.in = in
	return s.run(ctx, in, started)
}

// partialSandbox declares what the substrate kind does but can't run a whole run.
type partialSandbox struct{ closed int }

func (s *partialSandbox) Kind() api.SandboxKind { return api.SandboxSubstrate }
func (s *partialSandbox) Prepare(context.Context, *api.Spec) (*api.SandboxSession, error) {
	return &api.SandboxSession{}, nil
}
func (s *partialSandbox) Close() error              { s.closed++; return nil }
func (s *partialSandbox) IsolatesWorkspace() bool   { return true }
func (s *partialSandbox) ProvidesEgressProxy() bool { return true }

var _ = Describe("promptrun.Run with a sandbox that runs whole runs", func() {
	var sandbox *wholeRunSandbox
	BeforeEach(func() {
		sandbox = &wholeRunSandbox{}
		api.RegisterSandbox(api.SandboxSubstrate, func(api.SandboxConfig) (api.Sandbox, error) { return sandbox, nil })
		// A run that falls through to local execution must fail here rather than start a real
		// agent CLI on this machine.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	wholeRun := func() promptrun.Input {
		return promptrun.Input{
			Resolved: api.ResolvedSpec{Spec: api.Spec{
				Model:  api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeCLI},
				Prompt: api.Prompt{User: "fix the build"},
			}},
			Config:  ai.Config{SandboxSelection: &api.SandboxConfig{Kind: api.SandboxSubstrate, Name: "substrate-pool"}},
			Timeout: time.Minute,
		}
	}

	It("hands the run to the sandbox and relays what it reports", func(ctx SpecContext) {
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(started(in.Resolved.Spec)).To(Succeed())
			in.OnEvent(1, ai.Event{Kind: ai.EventText, Text: "fixing"})
			return promptrun.Result{Response: &api.Response{Text: "done in the environment"}, CostUSD: 0.2}, nil
		}
		var events []ai.Event
		in := wholeRun()
		in.OnEvent = func(_ int, event ai.Event) { events = append(events, event) }

		result, err := promptrun.Run(ctx, in)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Response.Text).To(Equal("done in the environment"))
		Expect(result.CostUSD).To(Equal(0.2))
		Expect(sandbox.in.Resolved.Spec.Prompt.User).To(Equal("fix the build"))
		Expect(events).To(Equal([]ai.Event{{Kind: ai.EventText, Text: "fixing"}}))
		Expect(sandbox.closed).To(Equal(1))
	})

	It("refuses the deprecated CanUseTool, whose legacy routing can't reach the environment", func(ctx SpecContext) {
		in := wholeRun()
		in.Config.CanUseTool = func(context.Context, api.ApprovalRequest) (api.ApprovalDecision, error) {
			return api.ApprovalDecision{Allow: true}, nil
		}

		_, err := promptrun.Run(ctx, in)
		Expect(err).To(MatchError(`promptrun: sandbox "substrate" runs the whole run in an environment of its own, which asks its approvals through Config.OnApproval; set that instead of the deprecated CanUseTool`))
		Expect(sandbox.in.Resolved.Spec.Prompt.User).To(BeEmpty(), "nothing was handed over")
	})

	It("refuses a spec that declares the sandbox but resolved no selection", func(ctx SpecContext) {
		in := wholeRun()
		in.Config.SandboxSelection = nil
		in.Resolved.Spec.Sandbox = &api.SandboxRef{Mode: api.SandboxSubstrate}

		_, err := promptrun.Run(ctx, in)
		Expect(err).To(MatchError(`sandbox mode "substrate" requires a resolved Config.SandboxSelection before running`))
	})

	It("reports a run its context ended as stopped", func(ctx SpecContext) {
		sandbox.run = func(ctx context.Context, _ promptrun.Input, _ func(api.Spec) error) (promptrun.Result, error) {
			<-ctx.Done()
			return promptrun.Result{}, nil
		}
		in := wholeRun()
		in.Timeout = 50 * time.Millisecond

		_, err := promptrun.Run(ctx, in)
		Expect(err).To(MatchError("promptrun: run stopped: context deadline exceeded"))
		Expect(sandbox.closed).To(Equal(1))
	})

	It("files a recorded run from what the runner relays", func(ctx SpecContext) {
		db := openRecordDB()
		providerSessionID := uuid.NewString()
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			spec := in.Resolved.Spec
			spec.SetCwd("/workspace/src")
			Expect(started(spec)).To(Succeed())
			in.OnEvent(1, ai.Event{Kind: ai.EventSystem, SessionID: providerSessionID})
			return promptrun.Result{Response: &api.Response{Text: "done in the environment"}, Passed: true}, nil
		}
		in := wholeRun()
		admitted := 0
		in.Record = &promptrun.Recording{
			DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString(),
			Admitted: func() error {
				Expect(sandbox.in.Resolved.Spec.Prompt.User).To(BeEmpty(), "the host hears of the admission before the run is handed over")
				admitted++
				return nil
			},
		}

		result, err := promptrun.Run(ctx, in)
		Expect(err).NotTo(HaveOccurred())
		Expect(admitted).To(Equal(1))

		run, err := db.GetPromptRun(ctx, result.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.State).To(Equal(database.PromptRunStateSucceeded))
		Expect(run.StartedAt).NotTo(BeNil(), "the runner's start is the run's")
		Expect(run.ResultText).To(Equal("done in the environment"))
		admission, err := db.GetSession(ctx, run.SessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(admission.CWD).To(Equal("/workspace/src"), "the run started where the runner says it did")
		Expect(admission.ProviderSessionID).To(Equal(providerSessionID), "the relayed events are observed")
	})

	// detachedRun records a run whose runner starts it, relays what before does, and returns once
	// its caller detaches, leaving it running.
	detachedRun := func(ctx context.Context, in promptrun.Input, before func(promptrun.Input)) promptrun.Result {
		sandbox.run = func(ctx context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(started(in.Resolved.Spec)).To(Succeed())
			before(in)
			<-ctx.Done()
			return promptrun.Result{}, fmt.Errorf("substrate run 0123456789ab: %w", context.Cause(ctx))
		}
		ctx, detach := context.WithCancelCause(ctx)
		time.AfterFunc(200*time.Millisecond, func() { detach(promptrun.ErrDetached) })
		result, err := promptrun.Run(ctx, in)
		Expect(err).To(MatchError(promptrun.ErrDetached))
		return result
	}

	sessionOf := func(ctx context.Context, db *database.DB, run uuid.UUID) uuid.UUID {
		recorded, err := db.GetPromptRun(ctx, run)
		Expect(err).NotTo(HaveOccurred())
		return recorded.SessionID
	}

	It("leaves a recorded run running when its caller detaches", func(ctx SpecContext) {
		db := openRecordDB()
		in := wholeRun()
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}

		result := detachedRun(ctx, in, func(promptrun.Input) {})

		Expect(result.PromptRunID).NotTo(Equal(uuid.Nil))
		run, err := db.GetPromptRun(ctx, result.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.State).To(Equal(database.PromptRunStateRunning), "a caller takes the run over from where it runs on")
		Expect(run.FinishedAt).To(BeNil())
	})

	It("takes a recorded run over in place, keeping what its environment said before", func(ctx SpecContext) {
		db := openRecordDB()
		in := wholeRun()
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}
		first := detachedRun(ctx, in, func(in promptrun.Input) {
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "created", Data: map[string]any{"environment": "captain-run-0123456789ab", "worker": "worker-1"}})
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "attached", Data: map[string]any{"process": "p-1"}})
		})

		// The caller that started it stopped a moment ago, on another host: its heartbeat is fresh.
		Expect(db.Gorm().WithContext(ctx).Exec(`UPDATE captain_prompt_runs SET owner_host_id = 'caller-before', owner_pid = 1,
			owner_started_at = now(), owner_token = ?, owner_heartbeat_at = now() WHERE id = ?`, uuid.New(), first.PromptRunID).Error).To(Succeed())
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(string(in.TakeOver)).To(Equal(`{"process":"p-1"}`))
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "taken-over", Data: map[string]any{"process": "p-1"}})
			Expect(started(in.Resolved.Spec)).To(Succeed())
			return promptrun.Result{Response: &api.Response{Text: "done after the take-over"}, Passed: true}, nil
		}
		takeOver := wholeRun()
		takeOver.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{SessionID: sessionOf(ctx, db, first.PromptRunID)},
			PromptRunID: first.PromptRunID, AdmissionKey: in.Record.AdmissionKey}
		takeOver.TakeOver, takeOver.Seen = []byte(`{"process":"p-1"}`), 1
		result, err := promptrun.Run(ctx, takeOver)
		Expect(err).NotTo(HaveOccurred())

		Expect(result.PromptRunID).To(Equal(first.PromptRunID), "the run taken over is the run, not another")
		run, err := db.GetPromptRun(ctx, first.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.State).To(Equal(database.PromptRunStateSucceeded))
		Expect(run.ResultText).To(Equal("done after the take-over"))
		Expect(run.Metadata["sandbox"]).To(And(
			HaveKeyWithValue("environment", "captain-run-0123456789ab"),
			HaveKeyWithValue("worker", "worker-1"),
			HaveKeyWithValue("process", "p-1"),
		), "what the environment said before the take-over stays")
	})

	It("rewrites a taken-over API-mode run's transcript from the turns it replays", func(ctx SpecContext) {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		db := openRecordDB()
		in := wholeRun()
		in.Resolved.Spec.Model = api.Model{Name: apiModel, Provider: api.Anthropic, Mode: api.ModeAPI}
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}
		asked := apiTurn(api.RoleUser, nil, api.Part{Type: api.PartText, Text: "Triage this TODO."})
		answered := apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500}, api.Part{Type: api.PartText, Text: "Looking."})
		first := detachedRun(ctx, in, func(in promptrun.Input) {
			in.OnEvent(1, asked)
			in.OnEvent(1, answered)
		})

		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(started(in.Resolved.Spec)).To(Succeed())
			in.OnEvent(1, asked)
			in.OnEvent(1, answered)
			in.OnEvent(2, apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 100, OutputTokens: 50}, api.Part{Type: api.PartText, Text: `{"summary":"done"}`}))
			return promptrun.Result{Response: &api.Response{Text: `{"summary":"done"}`}, Passed: true}, nil
		}
		takeOver := wholeRun()
		takeOver.Resolved.Spec.Model = in.Resolved.Spec.Model
		takeOver.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{SessionID: sessionOf(ctx, db, first.PromptRunID)},
			PromptRunID: first.PromptRunID, AdmissionKey: in.Record.AdmissionKey}
		takeOver.TakeOver, takeOver.Seen = []byte(`{}`), 3
		_, err := promptrun.Run(ctx, takeOver)
		Expect(err).NotTo(HaveOccurred())

		run, err := db.GetPromptRun(ctx, first.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.ExecutionSessionID).NotTo(BeNil())
		transcript, err := db.GetSession(ctx, *run.ExecutionSessionID)
		Expect(err).NotTo(HaveOccurred())
		path, err := history.APITranscriptPath(transcript.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Count(string(data), `"subtype":"init"`)).To(Equal(1), "one conversation, started once")
		Expect(strings.Count(string(data), "Triage this TODO.")).To(Equal(1))
		Expect(strings.Count(string(data), "Looking.")).To(Equal(1))
		Expect(strings.Count(string(data), `{\"summary\":\"done\"}`)).To(Equal(1), string(data))
	})

	It("writes a recorded API-mode run's transcript from the turns the runner relays, which files their calls", func(ctx SpecContext) {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		db := openRecordDB()
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(started(in.Resolved.Spec)).To(Succeed())
			in.OnEvent(1, apiTurn(api.RoleUser, nil, api.Part{Type: api.PartText, Text: "Triage this TODO."}))
			in.OnEvent(1, apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500},
				api.Part{Type: api.PartText, Text: `{"summary":"done"}`}))
			return promptrun.Result{Response: &api.Response{Text: `{"summary":"done"}`}, Passed: true}, nil
		}
		in := wholeRun()
		in.Resolved.Spec.Model = api.Model{Name: apiModel, Provider: api.Anthropic, Mode: api.ModeAPI}
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}

		result, err := promptrun.Run(ctx, in)
		Expect(err).NotTo(HaveOccurred())

		run, err := db.GetPromptRun(ctx, result.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.ExecutionSessionID).NotTo(BeNil(), "the host binds the transcript it writes for the run")
		transcript, err := db.GetSession(ctx, *run.ExecutionSessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(transcript.Source).To(Equal(api.TranscriptSourceAPI))
		path, err := history.APITranscriptPath(transcript.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		input, err := monitor.BuildIngestInput(ctx, db, transcript.HostID, api.TranscriptSourceAPI, path)
		Expect(err).NotTo(HaveOccurred())
		ingested, err := db.IngestTranscript(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		Expect(ingested.ID).To(Equal(transcript.ID), "the calls land on the transcript session the run bound, under its admission session")
		Expect(ingested.ParentSessionID).To(HaveValue(Equal(run.SessionID)))

		var calls []struct {
			Model, Provider, Mode     string
			InputTokens, OutputTokens int64
		}
		Expect(db.Gorm().WithContext(ctx).Raw(`SELECT calls.model, calls.provider, calls.mode, calls.input_tokens, calls.output_tokens
			FROM captain_model_calls calls JOIN captain_turns turns ON turns.id = calls.turn_id WHERE turns.session_id = ?`,
			ingested.ID).Scan(&calls).Error).To(Succeed())
		Expect(calls).To(ConsistOf(And(
			HaveField("Model", apiModel), HaveField("Provider", "anthropic"), HaveField("Mode", string(api.ModeAPI)),
			HaveField("InputTokens", BeEquivalentTo(2000)), HaveField("OutputTokens", BeEquivalentTo(500)),
		)))
		overview, err := db.GetSessionOverviewByIdentity(ctx, ingested.ID.String())
		Expect(err).NotTo(HaveOccurred())
		Expect(overview.CostUSD).To(BeNumerically(">", 0), "the call is priced from its model")
	})

	It("leaves an API-mode run's Claude agent fallback, whose own transcript the environment ships, out of the API transcript", func(ctx SpecContext) {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		db := openRecordDB()
		served, agent := api.RuntimeOf(api.Anthropic, api.ModeAPI), api.RuntimeOf(api.Anthropic, api.ModeAgent)
		stamped := func(runtime api.Runtime, ev ai.Event) ai.Event {
			ev.Runtime = runtime
			return ev
		}
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			Expect(started(in.Resolved.Spec)).To(Succeed())
			in.OnEvent(1, stamped(served, apiTurn(api.RoleUser, nil, api.Part{Type: api.PartText, Text: "Triage this TODO."})))
			in.OnEvent(1, stamped(served, apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500},
				api.Part{Type: api.PartText, Text: "Looking."})))
			// The API model failed the next turn before answering, and the Claude agent took it.
			in.OnEvent(2, ai.Event{Kind: ai.EventSystem, SessionID: "claude-fallback-session", Model: "claude-sonnet-5", Runtime: agent})
			in.OnEvent(2, stamped(agent, ai.Event{Kind: ai.EventTurn, Model: "claude-sonnet-5", Usage: &ai.Usage{InputTokens: 700, OutputTokens: 70},
				Message: &api.Message{Role: api.RoleAssistant, Parts: []api.Part{{Type: api.PartText, Text: "Triaged."}}}}))
			return promptrun.Result{Response: &api.Response{Text: "Triaged."}, Passed: true}, nil
		}
		in := wholeRun()
		in.Resolved.Spec.Model = api.Model{Name: apiModel, Provider: api.Anthropic, Mode: api.ModeAPI}
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}

		result, err := promptrun.Run(ctx, in)
		Expect(err).NotTo(HaveOccurred())

		run, err := db.GetPromptRun(ctx, result.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.ExecutionSessionID).NotTo(BeNil())
		transcript, err := db.GetSession(ctx, *run.ExecutionSessionID)
		Expect(err).NotTo(HaveOccurred())
		path, err := history.APITranscriptPath(transcript.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("Looking."))
		Expect(string(data)).NotTo(ContainSubstring("Triaged."), "the agent's turn is in the Claude transcript the environment ships")

		input, err := monitor.BuildIngestInput(ctx, db, transcript.HostID, api.TranscriptSourceAPI, path)
		Expect(err).NotTo(HaveOccurred())
		ingested, err := db.IngestTranscript(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		var calls []struct {
			Model, Mode               string
			InputTokens, OutputTokens int64
		}
		Expect(db.Gorm().WithContext(ctx).Raw(`SELECT calls.model, calls.mode, calls.input_tokens, calls.output_tokens
			FROM captain_model_calls calls JOIN captain_turns turns ON turns.id = calls.turn_id WHERE turns.session_id = ?`,
			ingested.ID).Scan(&calls).Error).To(Succeed())
		Expect(calls).To(ConsistOf(And(
			HaveField("Model", apiModel), HaveField("Mode", string(api.ModeAPI)),
			HaveField("InputTokens", BeEquivalentTo(2000)), HaveField("OutputTokens", BeEquivalentTo(500)),
		)), "only the API-mode call, so ingesting the Claude transcript counts the agent's call once")
	})

	It("files where a recorded run's environment ran, and the sandbox it was asked to run in", func(ctx SpecContext) {
		db := openRecordDB()
		sandbox.run = func(_ context.Context, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
			spec := in.Resolved.Spec
			// The environment is the run's boundary, so the run in it reports no sandbox.
			spec.Sandbox = &api.SandboxRef{Mode: api.SandboxOff}
			Expect(started(spec)).To(Succeed())
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "created", Message: "created environment captain-run-1",
				Data: map[string]any{"environment": "captain-run-1", "atespace": "ate-env", "worker": "worker-a", "node": "node-a"}})
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "commits", Message: "brought the commits back",
				Data: map[string]any{"branch": "captain/substrate/1", "head": "abc123"}})
			in.OnEnvironmentEvent(promptrun.EnvironmentEvent{Kind: "deleted", Message: "deleted environment captain-run-1",
				Data: map[string]any{"environment": "captain-run-1"}})
			return promptrun.Result{Response: &api.Response{Text: "done"}, Passed: true}, nil
		}
		in := wholeRun()
		in.Resolved.Spec.Sandbox = &api.SandboxRef{Mode: api.SandboxSubstrate, Backend: "substrate-pool"}
		in.Record = &promptrun.Recording{DB: db, Placement: promptrun.Placement{Sessions: hostTree()}, AdmissionKey: "admission-" + uuid.NewString()}
		var heard []string
		in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) { heard = append(heard, event.Kind) }

		result, err := promptrun.Run(ctx, in)
		Expect(err).NotTo(HaveOccurred())

		Expect(heard).To(Equal([]string{"created", "commits", "deleted"}), "the caller still hears each event")
		run, err := db.GetPromptRun(ctx, result.PromptRunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Metadata).To(HaveKeyWithValue("sandbox", map[string]any{
			"kind": "substrate", "backend": "substrate-pool",
			"environment": "captain-run-1", "atespace": "ate-env", "worker": "worker-a", "node": "node-a",
			"branch": "captain/substrate/1", "head": "abc123",
		}))
		Expect(run.RenderedSpec).To(HaveKeyWithValue("sandbox", map[string]any{"mode": "substrate", "backend": "substrate-pool"}))
	})
})

var _ = Describe("a sandbox kind that runs whole runs", func() {
	It("must be able to run one", func() {
		partial := &partialSandbox{}
		api.RegisterSandbox(api.SandboxSubstrate, func(api.SandboxConfig) (api.Sandbox, error) { return partial, nil })

		_, err := api.NewSandbox(api.SandboxConfig{Kind: api.SandboxSubstrate})
		Expect(err).To(MatchError(`sandbox "substrate" declares capability "remote-run" but its adapter does not implement it`))
		Expect(partial.closed).To(Equal(1))
	})
})
