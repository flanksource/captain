// Specs for the transcripts a run with no recording writes of the calls its caller doesn't transcribe: an
// agent's API-mode fallback, a verification prompt and a CLI's reported usage, each ingested as its own session.
package promptrun_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/agent/verify"
	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/monitor"
	"github.com/flanksource/captain/pkg/promptrun"
)

// fallingBackProvider is an agent run whose model failed before it answered, so an API-mode
// model answers instead: once it streams it reports the API-mode runtime and model, as ai's
// fallback provider reports the candidate it moved to.
type fallingBackProvider struct {
	apiEventsProvider
	streamed atomic.Bool
}

func (p *fallingBackProvider) GetModel() string {
	if p.streamed.Load() {
		return apiModel
	}
	return "claude-sonnet-5"
}

func (p *fallingBackProvider) GetRuntime() api.Runtime {
	if p.streamed.Load() {
		return api.RuntimeOf(api.Anthropic, api.ModeAPI)
	}
	return api.RuntimeOf(api.Anthropic, api.ModeAgent)
}

func (p *fallingBackProvider) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	p.streamed.Store(true)
	return p.apiEventsProvider.ExecuteStream(ctx, req)
}

const geminiModel = "gemini-3.8-flash"

// geminiCLIProvider is eventsProvider on the Gemini CLI, which keeps no transcript an environment
// sends: its terminal result reports the run's token counts.
type geminiCLIProvider struct{ eventsProvider }

func (p *geminiCLIProvider) GetModel() string        { return geminiModel }
func (p *geminiCLIProvider) GetRuntime() api.Runtime { return api.RuntimeOf(api.Google, api.ModeCLI) }

// apiJudge is an API-mode model judging a run: it answers a verification prompt's schema.
type apiJudge struct{ calls atomic.Int32 }

func (j *apiJudge) GetModel() string        { return apiModel }
func (j *apiJudge) GetRuntime() api.Runtime { return api.RuntimeOf(api.Anthropic, api.ModeAPI) }
func (j *apiJudge) Execute(_ context.Context, req ai.Request) (*ai.Response, error) {
	j.calls.Add(1)
	verdict := `{"ok":true,"reason":"the build passes"}`
	if err := json.Unmarshal([]byte(verdict), req.Prompt.Schema); err != nil {
		return nil, err
	}
	return &ai.Response{Text: verdict, Model: apiModel, Usage: ai.Usage{InputTokens: 900, OutputTokens: 40}}, nil
}

var _ = Describe("an environment's API-mode calls", func() {
	var cwd string

	BeforeEach(func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		cwd = GinkgoT().TempDir()
	})

	transcripts := func() []string {
		GinkgoHelper()
		root, err := history.APITranscriptRoot()
		Expect(err).NotTo(HaveOccurred())
		paths, err := filepath.Glob(filepath.Join(root, "*.jsonl"))
		Expect(err).NotTo(HaveOccurred())
		return paths
	}

	type call struct {
		Model, Provider, Mode     string
		InputTokens, OutputTokens int64
	}
	ingest := func(ctx context.Context, path string) []call {
		GinkgoHelper()
		db := openRecordDB()
		input, err := monitor.BuildIngestInput(ctx, db, database.LocalHostID(), api.TranscriptSourceAPI, path)
		Expect(err).NotTo(HaveOccurred())
		session, err := db.IngestTranscript(ctx, input)
		Expect(err).NotTo(HaveOccurred())
		var calls []call
		Expect(db.Gorm().WithContext(ctx).Raw(`SELECT calls.model, calls.provider, calls.mode, calls.input_tokens, calls.output_tokens
			FROM captain_model_calls calls JOIN captain_turns turns ON turns.id = calls.turn_id WHERE turns.session_id = ?`,
			session.ID).Scan(&calls).Error).To(Succeed())
		return calls
	}

	spec := func(model api.Model) api.ResolvedSpec {
		resolved := api.ResolvedSpec{Spec: api.Spec{Model: model, Prompt: api.Prompt{User: "Fix the build."}}}
		resolved.Spec.SetCwd(cwd)
		return resolved
	}
	agentModel := api.Model{Name: "claude-sonnet-5", Provider: api.Anthropic, Mode: api.ModeAgent}

	It("writes an agent's API-mode fallback, which ingests as a session of API-mode calls", func(ctx SpecContext) {
		provider := &fallingBackProvider{apiEventsProvider: apiEventsProvider{eventsProvider{events: []ai.Event{
			apiTurn(api.RoleUser, nil, api.Part{Type: api.PartText, Text: "Fix the build."}),
			apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500}, api.Part{Type: api.PartText, Text: "Fixed."}),
			{Kind: ai.EventResult, Success: true, Model: apiModel, Usage: &ai.Usage{InputTokens: 2000, OutputTokens: 500}},
		}}}}
		_, err := promptrun.Run(ctx, promptrun.Input{
			Resolved: spec(agentModel), Provider: provider, Timeout: testTimeout, TranscribeAPICalls: true,
		})
		Expect(err).NotTo(HaveOccurred())

		written := transcripts()
		Expect(written).To(HaveLen(1))
		Expect(ingest(ctx, written[0])).To(ConsistOf(call{
			Model: apiModel, Provider: "anthropic", Mode: string(api.ModeAPI), InputTokens: 2000, OutputTokens: 500,
		}))
	})

	It("writes a verification prompt an API-mode model judged", func(ctx SpecContext) {
		judge := &apiJudge{}
		resolved := spec(agentModel)
		resolved.Spec.Workflow = &api.Workflow{Verify: &api.Verify{Prompts: []string{writeJudgePrompt(cwd)}}}
		result, err := promptrun.Run(ctx, promptrun.Input{
			Resolved: resolved, Provider: &scriptedProvider{model: "claude-sonnet-5"}, Timeout: testTimeout,
			TranscribeAPICalls: true, Verify: verify.Options{Provider: judge},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Passed).To(BeTrue())
		Expect(judge.calls.Load()).To(BeEquivalentTo(1))

		written := transcripts()
		Expect(written).To(HaveLen(1))
		Expect(ingest(ctx, written[0])).To(ConsistOf(call{
			Model: apiModel, Provider: "anthropic", Mode: string(api.ModeAPI), InputTokens: 900, OutputTokens: 40,
		}))
		data, err := os.ReadFile(written[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("Judge the work in"), "the prompt the judge was asked")
		Expect(string(data)).To(ContainSubstring("the build passes"), "the verdict it gave")
	})

	It("writes the token counts a CLI that keeps no transcript the environment sends reports, which ingest as its model's call", func(ctx SpecContext) {
		provider := &geminiCLIProvider{eventsProvider{events: []ai.Event{
			{Kind: ai.EventSystem, Tool: "SessionInit", SessionID: "gemini-session", Model: geminiModel},
			{Kind: ai.EventText, Text: "Fixed.", SessionID: "gemini-session", Model: geminiModel},
			{Kind: ai.EventResult, Success: true, SessionID: "gemini-session", Model: geminiModel,
				Usage: &ai.Usage{InputTokens: 3000, OutputTokens: 200, CacheReadTokens: 500}},
		}}}
		_, err := promptrun.Run(ctx, promptrun.Input{
			Resolved: spec(api.Model{Name: geminiModel, Provider: api.Google, Mode: api.ModeCLI}),
			Provider: provider, Timeout: testTimeout, TranscribeAPICalls: true,
		})
		Expect(err).NotTo(HaveOccurred())

		written := transcripts()
		Expect(written).To(HaveLen(1))
		Expect(ingest(ctx, written[0])).To(ConsistOf(call{
			Model: geminiModel, Provider: "google", Mode: string(api.ModeAPI), InputTokens: 3000, OutputTokens: 200,
		}))
	})

	It("leaves an agent's usage to the transcript the agent keeps, which the environment sends", func(ctx SpecContext) {
		provider := &eventsProvider{events: []ai.Event{
			{Kind: ai.EventText, Text: "Fixed.", Model: "claude-sonnet-5"},
			{Kind: ai.EventResult, Success: true, Model: "claude-sonnet-5", Usage: &ai.Usage{InputTokens: 2000, OutputTokens: 500}},
		}}
		_, err := promptrun.Run(ctx, promptrun.Input{
			Resolved: spec(agentModel), Provider: provider, Timeout: testTimeout, TranscribeAPICalls: true,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(transcripts()).To(BeEmpty())
	})

	It("leaves a whole API-mode run to the caller, which transcribes the turns relayed to it", func(ctx SpecContext) {
		provider := &apiEventsProvider{eventsProvider{events: []ai.Event{
			apiTurn(api.RoleUser, nil, api.Part{Type: api.PartText, Text: "Fix the build."}),
			apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500}, api.Part{Type: api.PartText, Text: "Fixed."}),
			{Kind: ai.EventResult, Success: true, Model: apiModel},
		}}}
		_, err := promptrun.Run(ctx, promptrun.Input{
			Resolved: spec(api.Model{Name: apiModel, Provider: api.Anthropic, Mode: api.ModeAPI}),
			Provider: provider, Timeout: testTimeout, TranscribeAPICalls: true,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(transcripts()).To(BeEmpty())
	})

	It("writes nothing for a run that doesn't ask it to", func(ctx SpecContext) {
		provider := &fallingBackProvider{apiEventsProvider: apiEventsProvider{eventsProvider{events: []ai.Event{
			apiTurn(api.RoleAssistant, &ai.Usage{InputTokens: 2000, OutputTokens: 500}, api.Part{Type: api.PartText, Text: "Fixed."}),
			{Kind: ai.EventResult, Success: true, Model: apiModel},
		}}}}
		_, err := promptrun.Run(ctx, promptrun.Input{Resolved: spec(agentModel), Provider: provider, Timeout: testTimeout})
		Expect(err).NotTo(HaveOccurred())
		Expect(transcripts()).To(BeEmpty())
	})
})
