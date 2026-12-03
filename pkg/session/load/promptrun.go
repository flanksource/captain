package load

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session"
)

// PromptRunFacts is what a captain-launched prompt run knows about the session
// it produced: the prompt it was given, what came back, and the runtime it
// resolved to. Runtime is flattened to the values the wiring layer already
// picked (resolved before requested), so composition stays free of the store.
type PromptRunFacts struct {
	RunID            string
	State            string
	PromptMarkdown   string
	ResultText       string
	ResultJSON       map[string]any
	Verifications    []session.Verification
	RenderedSpec     map[string]any
	Metadata         map[string]any
	Error            string
	Provider         string
	Model            string
	Mode             string
	Effort           string
	QueuedAt         time.Time
	StartedAt        *time.Time
	FinishedAt       *time.Time
	SuppressMessages bool
}

// PromptRun contributes the run's own facts to the session it produced.
//
// It is one contributor, not a constructor plus an enricher. Previously a run
// only built a session when no transcript had been recorded, and the enricher
// that ran otherwise carried a strict subset — so a run whose transcript existed
// silently lost its rendered spec, its structured output and its failure. Every
// fact here now applies whatever else was found; only the synthesised messages
// stand down, and only when a real transcript already claimed them.
func PromptRun(facts PromptRunFacts) Contributor { return promptRunContributor{facts: facts} }

type promptRunContributor struct {
	facts PromptRunFacts
}

func (c promptRunContributor) Source() Source { return SourcePromptRun }

func (c promptRunContributor) Contribute(_ context.Context, aggregate *session.Session, prov *Provenance) error {
	if c.facts.RunID == "" {
		return ErrNoFacts
	}
	c.mergeRuntime(aggregate)
	aggregate.Verifications = c.facts.Verifications
	if err := c.enrichAttachments(aggregate); err != nil {
		return err
	}
	resultText, err := c.resultText()
	if err != nil {
		return err
	}
	if !c.facts.SuppressMessages && prov.Claim(FacetMessages, SourcePromptRun) {
		if c.facts.PromptMarkdown != "" {
			aggregate.Messages = append(aggregate.Messages, c.message("user", c.facts.PromptMarkdown))
		}
		if resultText != "" {
			aggregate.Messages = append(aggregate.Messages, c.message("assistant", resultText))
		}
	}
	if err := c.appendVerificationMessages(aggregate); err != nil {
		return err
	}
	if c.facts.Error != "" {
		aggregate.Events = append(aggregate.Events, session.Event{
			Type: "error", Scope: "prompt_run", Timestamp: c.facts.FinishedAt, UUID: c.facts.RunID,
			Data: map[string]any{"message": c.facts.Error, "state": c.facts.State},
		})
	}
	// A whole run's environment said where it ran: shown with the session's events.
	if sandbox, ok := c.facts.Metadata["sandbox"].(map[string]any); ok {
		aggregate.Events = append(aggregate.Events, session.Event{
			Type: "sandbox", Scope: "prompt_run", Timestamp: c.facts.StartedAt, UUID: c.facts.RunID, Data: sandbox,
		})
	}
	if !prov.Claim(FacetPrompt, SourcePromptRun) {
		return nil
	}
	if len(c.facts.RenderedSpec) > 0 {
		rendered, marshalErr := json.Marshal(c.facts.RenderedSpec)
		if marshalErr != nil {
			return fmt.Errorf("encode prompt run %s rendered spec: %w", c.facts.RunID, marshalErr)
		}
		aggregate.Prompt = rendered
	}
	if len(c.facts.Metadata) > 0 {
		aggregate.PromptRunMetadata = c.facts.Metadata
	}
	output, err := c.structuredOutput()
	aggregate.StructuredOutput = output
	return err
}

func (c promptRunContributor) appendVerificationMessages(aggregate *session.Session) error {
	seen := map[int]bool{}
	for _, message := range aggregate.Messages {
		for _, part := range message.Parts {
			if part.Type != session.PartVerify {
				continue
			}
			var report api.VerifyReport
			if err := json.Unmarshal(part.Data, &report); err != nil {
				return fmt.Errorf("decode session verification notice: %w", err)
			}
			seen[report.Iteration] = true
		}
	}
	for _, verification := range c.facts.Verifications {
		if seen[verification.Iteration] {
			continue
		}
		raw, err := json.Marshal(verification.Report)
		if err != nil {
			return fmt.Errorf("encode prompt run %s verification %d: %w", c.facts.RunID, verification.Iteration, err)
		}
		role := session.RoleVerifyFailed
		if verification.Report.Passed {
			role = session.RoleVerified
		}
		aggregate.Messages = append(aggregate.Messages, session.Message{
			ID: fmt.Sprintf("%s-verify-%d", c.facts.RunID, verification.Iteration), Role: role,
			Parts: []session.Part{
				{Type: session.PartText, Text: fmt.Sprintf("%s · %s · iteration %d", verification.Report.Kind, verification.Report.State, verification.Iteration)},
				{Type: session.PartVerify, Data: raw},
			},
		})
	}
	return nil
}

func (c promptRunContributor) enrichAttachments(aggregate *session.Session) error {
	prompt, ok := c.facts.RenderedSpec["prompt"].(map[string]any)
	if !ok || prompt["attachments"] == nil {
		return nil
	}
	raw, err := json.Marshal(prompt["attachments"])
	if err != nil {
		return fmt.Errorf("encode prompt run %s attachments: %w", c.facts.RunID, err)
	}
	var attachments []api.AttachmentRef
	if err := json.Unmarshal(raw, &attachments); err != nil {
		return fmt.Errorf("decode prompt run %s attachments: %w", c.facts.RunID, err)
	}
	byID := make(map[string]api.AttachmentRef, len(attachments))
	for _, attachment := range attachments {
		if err := attachment.Validate(); err != nil {
			return fmt.Errorf("validate prompt run %s attachment: %w", c.facts.RunID, err)
		}
		byID[attachment.ID] = attachment
	}
	for messageIndex := range aggregate.Messages {
		for partIndex := range aggregate.Messages[messageIndex].Parts {
			part := &aggregate.Messages[messageIndex].Parts[partIndex]
			attachment, ok := byID[part.AttachmentID]
			if part.Type != session.PartFile || !ok {
				continue
			}
			if attachment.Filename != "" {
				part.Filename = attachment.Filename
			}
			if attachment.MediaType != "" {
				part.MediaType = attachment.MediaType
			}
			if part.URL == "" {
				part.URL = "/api/attachments/" + attachment.ID
			}
		}
	}
	return nil
}

func (c promptRunContributor) mergeRuntime(aggregate *session.Session) {
	setString(&aggregate.InitialPrompt, c.facts.PromptMarkdown)
	setString(&aggregate.Provider, c.facts.Provider)
	setString(&aggregate.Model, c.facts.Model)
	setString(&aggregate.ReasoningEffort, c.facts.Effort)
	setMode(&aggregate.ModelMode, api.RuntimeMode(c.facts.Mode))
	started := c.facts.StartedAt
	if started == nil || started.IsZero() {
		started = &c.facts.QueuedAt
	}
	setTime(&aggregate.StartedAt, started)
	setTime(&aggregate.EndedAt, c.facts.FinishedAt)
}

func (c promptRunContributor) message(role, text string) session.Message {
	return session.Message{
		ID: PromptRunMessageID(c.facts.RunID, role), Role: role, Placeholder: true,
		Parts: []session.Part{{Type: session.PartText, Text: text}},
	}
}

// PromptRunMessageID is the id of the placeholder message a prompt run
// synthesises for role while its session has no transcript.
func PromptRunMessageID(runID, role string) string { return runID + "-" + role }

func (c promptRunContributor) resultText() (string, error) {
	if c.facts.ResultText != "" {
		return c.facts.ResultText, nil
	}
	if len(c.facts.ResultJSON) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(c.facts.ResultJSON)
	if err != nil {
		return "", fmt.Errorf("encode prompt run %s result: %w", c.facts.RunID, err)
	}
	return string(raw), nil
}

// structuredOutput decodes the object a schema-constrained run returned. A run
// whose spec declares no output schema has none by construction; a run that
// declares one and returned something a schema could not have produced is
// reported rather than silently read as having returned nothing.
func (c promptRunContributor) structuredOutput() (map[string]any, error) {
	if c.facts.ResultJSON != nil {
		return c.facts.ResultJSON, nil
	}
	if !declaresOutputSchema(c.facts.RenderedSpec) || !json.Valid([]byte(c.facts.ResultText)) {
		return nil, nil
	}
	var output map[string]any
	if err := json.Unmarshal([]byte(c.facts.ResultText), &output); err != nil {
		return nil, fmt.Errorf("decode prompt run %s structured output: %w", c.facts.RunID, err)
	}
	return output, nil
}

// declaresOutputSchema reads the rendered spec, which is the plain api.Spec the
// run executed: its output schema is prompt.schemaJSON.
func declaresOutputSchema(rendered map[string]any) bool {
	prompt, ok := rendered["prompt"].(map[string]any)
	if !ok {
		return false
	}
	schema, ok := prompt["schemaJSON"].(map[string]any)
	return ok && len(schema) > 0
}
