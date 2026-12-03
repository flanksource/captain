package load_test

import (
	"context"
	"encoding/json"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/load"
)

var _ = Describe("PromptRun", func() {
	queued := time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC)
	finished := queued.Add(time.Minute)

	run := load.PromptRunFacts{
		RunID: "9b1d0a5e-0000-4000-8000-0000000000aa", State: "failed",
		PromptMarkdown: "review the diff", ResultText: `{"verdict":"pass"}`,
		RenderedSpec: map[string]any{
			"model":  "claude-opus-4",
			"prompt": map[string]any{"schemaJSON": map[string]any{"type": "object"}},
		},
		Metadata: map[string]any{"specTrace": []any{map[string]any{"name": "request"}}},
		Error:    "provider hung up", Provider: "anthropic", Model: "claude-opus-4",
		Mode: "cli", Effort: "high", QueuedAt: queued, FinishedAt: &finished,
	}

	It("applies every prompt-run fact even when a transcript already won the messages", func() {
		// The defect: a transcript made loadSessionDetail skip sessionFromPromptRun
		// entirely, dropping the run's prompt, structured output and error event.
		result, failures := load.Load(context.Background(),
			load.Transcript(&session.Session{Messages: []session.Message{{ID: "transcript-m1", Parts: []session.Part{{Type: session.PartText, Text: "answer"}}}}}),
			load.PromptRun(run))

		Expect(failures).To(BeEmpty())
		Expect(messageIDs(result.Session)).To(Equal([]string{"transcript-m1"}))
		Expect(string(result.Session.Prompt)).To(ContainSubstring(`"schemaJSON"`))
		Expect(result.Session.StructuredOutput).To(Equal(map[string]any{"verdict": "pass"}))
		Expect(result.Session.Events).To(HaveLen(1))
		Expect(result.Session.Events[0].Data).To(HaveKeyWithValue("message", "provider hung up"))
		Expect(result.Provenance.Of(load.FacetPrompt)).To(Equal(load.SourcePromptRun))
		Expect(result.Provenance.Of(load.FacetMessages)).To(Equal(load.SourceTranscript))
	})

	It("enriches transcript file parts from the realized prompt attachment metadata", func() {
		const attachmentID = "sha256:7d432b84dfb5e1cda66c73adae2848da8f2afea3f6f1bd255f517ebce71b3d8e"
		withAttachment := run
		withAttachment.RenderedSpec = map[string]any{
			"model": "claude-opus-4",
			"prompt": map[string]any{
				"schemaJSON": map[string]any{"type": "object"},
				"attachments": []any{map[string]any{
					"id": attachmentID, "filename": "scorecard.png", "mediaType": "image/png", "size": float64(492991),
				}},
			},
		}
		transcript := &session.Session{Messages: []session.Message{{
			ID: "transcript-m1", Role: "user", Parts: []session.Part{{
				Type: session.PartFile, AttachmentID: attachmentID, URL: "/api/attachments/" + attachmentID,
			}},
		}}}

		result, failures := load.Load(context.Background(), load.Transcript(transcript), load.PromptRun(withAttachment))

		Expect(failures).To(BeEmpty())
		Expect(result.Session.Messages[0].Parts[0]).To(Equal(session.Part{
			Type: session.PartFile, AttachmentID: attachmentID, URL: "/api/attachments/" + attachmentID,
			Filename: "scorecard.png", MediaType: "image/png",
		}))
	})

	It("synthesises the prompt and result as placeholder messages when nothing else supplied any", func() {
		result, _ := load.Load(context.Background(), load.PromptRun(run))

		Expect(result.Session.Messages).To(Equal([]session.Message{
			{
				ID: run.RunID + "-user", Role: "user", Placeholder: true,
				Parts: []session.Part{{Type: session.PartText, Text: "review the diff"}},
			},
			{
				ID: run.RunID + "-assistant", Role: "assistant", Placeholder: true,
				Parts: []session.Part{{Type: session.PartText, Text: `{"verdict":"pass"}`}},
			},
		}))
		Expect(result.Provenance.Of(load.FacetMessages)).To(Equal(load.SourcePromptRun))
	})

	It("renders the result object as text when the run stored no result text", func() {
		jsonOnly := run
		jsonOnly.ResultText = ""
		jsonOnly.ResultJSON = map[string]any{"verdict": "fail"}

		result, _ := load.Load(context.Background(), load.PromptRun(jsonOnly))

		Expect(result.Session.Messages[1].Parts[0].Text).To(Equal(`{"verdict":"fail"}`))
		Expect(result.Session.StructuredOutput).To(Equal(map[string]any{"verdict": "fail"}))
	})

	It("decodes structured output only for a run whose spec declares an output schema", func() {
		unschematised := run
		unschematised.RenderedSpec = map[string]any{"model": "claude-opus-4"}

		result, _ := load.Load(context.Background(), load.PromptRun(unschematised))

		Expect(result.Session.StructuredOutput).To(BeNil())
	})

	It("prefers the persisted structured output over re-reading the result text", func() {
		// ResultJSON is what the run actually returned; ResultText is the raw
		// transport copy. When both are present the stored object wins, and the
		// text still stands as the assistant's message.
		both := run
		both.ResultJSON = map[string]any{"source": "stored"}
		both.ResultText = `{"source":"text"}`

		result, _ := load.Load(context.Background(), load.PromptRun(both))

		Expect(result.Session.StructuredOutput).To(Equal(map[string]any{"source": "stored"}))
		Expect(result.Session.Messages).To(HaveLen(2))
		Expect(result.Session.Messages[1].Parts[0].Text).To(Equal(`{"source":"text"}`))
	})

	It("projects typed verification into the session and a transcript without a notice", func() {
		verified := run
		verified.ResultJSON = map[string]any{"verdict": "pass"}
		report := api.VerifyReport{Kind: api.VerifyKindFixture, Name: "fixture", Ran: true, Passed: true, State: api.VerifyStatePassed, Iteration: 1}
		verified.Verifications = []session.Verification{{Iteration: 1, Report: report}}

		result, failures := load.Load(context.Background(), load.PromptRun(verified))

		Expect(failures).To(BeEmpty())
		Expect(result.Session.StructuredOutput).To(Equal(map[string]any{"verdict": "pass"}))
		Expect(result.Session.Verifications).To(Equal(verified.Verifications))
		Expect(result.Session.Messages).To(HaveLen(3))
		Expect(result.Session.Messages[2].Role).To(Equal(session.RoleVerified))
		Expect(result.Session.Messages[2].Parts[0].Text).To(ContainSubstring("fixture"))
		Expect(result.Session.Messages[2].Parts[1].Type).To(Equal(session.PartVerify))

		raw, err := json.Marshal(report)
		Expect(err).NotTo(HaveOccurred())
		withNotice, failures := load.Load(context.Background(), load.Transcript(&session.Session{Messages: []session.Message{{
			ID: "notice", Role: session.RoleVerified, Parts: []session.Part{{Type: session.PartVerify, Data: raw}},
		}}}), load.PromptRun(verified))
		Expect(failures).To(BeEmpty())
		Expect(withNotice.Session.Messages).To(HaveLen(1), "an existing notice already carries the report")
	})

	It("fills runtime and timing facts the overview left absent, without overwriting it", func() {
		overviewStart := queued.Add(-time.Hour)
		result, _ := load.Load(context.Background(),
			load.Overview(load.OverviewFacts{Provider: "overview-provider", StartedAt: &overviewStart}),
			load.PromptRun(run))

		Expect(result.Session.Provider).To(Equal("overview-provider"))
		Expect(result.Session.Model).To(Equal("claude-opus-4"))
		Expect(result.Session.ReasoningEffort).To(Equal("high"))
		Expect(result.Session.StartedAt).To(Equal(&overviewStart))
		Expect(result.Session.EndedAt).To(Equal(&finished))
	})

	It("falls back to the queue time when the run never started", func() {
		result, _ := load.Load(context.Background(), load.PromptRun(run))

		Expect(result.Session.StartedAt).To(Equal(&queued))
	})

	It("supplies the initial prompt when the overview has none", func() {
		result, _ := load.Load(context.Background(), load.PromptRun(run))

		Expect(result.Session.InitialPrompt).To(Equal("review the diff"))
	})

	It("exposes how the run's spec was resolved as its prompt-run metadata", func() {
		result, failures := load.Load(context.Background(), load.PromptRun(run))

		Expect(failures).To(BeEmpty())
		Expect(result.Session.PromptRunMetadata).To(Equal(map[string]any{
			"specTrace": []any{map[string]any{"name": "request"}},
		}))
		raw, err := json.Marshal(result.Session)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).To(ContainSubstring(`"promptRunMetadata":{"specTrace":[{"name":"request"}]}`))
	})

	It("lists where a whole run's environment ran among the session's events", func() {
		started := queued.Add(time.Second)
		ranElsewhere := run
		ranElsewhere.StartedAt = &started
		ranElsewhere.Metadata = map[string]any{"sandbox": map[string]any{
			"kind": "substrate", "backend": "remote-substrate", "environment": "captain-run-1", "worker": "worker-a",
		}}

		result, failures := load.Load(context.Background(), load.PromptRun(ranElsewhere))

		Expect(failures).To(BeEmpty())
		Expect(result.Session.Events).To(ContainElement(session.Event{
			Type: "sandbox", Scope: "prompt_run", Timestamp: &started, UUID: run.RunID,
			Data: map[string]any{"kind": "substrate", "backend": "remote-substrate", "environment": "captain-run-1", "worker": "worker-a"},
		}))
	})

	It("omits prompt-run metadata the run never recorded", func() {
		bare := run
		bare.Metadata = map[string]any{}

		result, _ := load.Load(context.Background(), load.PromptRun(bare))

		Expect(result.Session.PromptRunMetadata).To(BeNil())
		raw, err := json.Marshal(result.Session)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(raw)).NotTo(ContainSubstring("promptRunMetadata"))
	})

	It("treats an absent run as having nothing to say", func() {
		result, failures := load.Load(context.Background(), load.PromptRun(load.PromptRunFacts{}))

		Expect(failures).To(BeEmpty())
		Expect(result.Provenance.Of(load.FacetPrompt)).To(Equal(load.SourceNone))
		Expect(result.Session.Messages).To(BeEmpty())
	})
})
