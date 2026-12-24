// Transcripts a whole run's environment writes of the calls its agents' own transcripts miss: an
// agent's API-mode fallback, the verification prompts a model judges, and a CLI's reported usage.
package promptrun

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
)

// apiCalls writes, one session each, the transcripts of a run's API-mode calls that no recorder
// transcribes. The run's caller transcribes the turns relayed to it when its recorder transcribes
// the run (recorderTranscribes): a whole API-mode run's, its fallbacks' and its child prompts'.
type apiCalls struct {
	cwd               string
	callerTranscribes bool
}

// newAPICalls is in's apiCalls, which the caller of a run on runtime transcribes the relayed turns of
// as its recorder would.
func newAPICalls(in Input, runtime api.Runtime) *apiCalls {
	spec := in.Resolved.Spec
	return &apiCalls{
		cwd:               spec.Cwd(),
		callerTranscribes: recorderTranscribes(runtime, spec.IsVerifyOnly(), firstNonEmpty(in.Config.SessionID, spec.SessionID)),
	}
}

// conversation transcribes the turns provider streams while it serves the API mode, an agent or CLI
// run's API-mode fallback, and the token counts a CLI that keeps no transcript the environment sends
// reports. Nil when the caller transcribes them, or nothing is to be transcribed.
func (c *apiCalls) conversation(provider ai.Provider) *apiConversation {
	if c == nil || c.callerTranscribes || provider == nil {
		return nil
	}
	return &apiConversation{cwd: c.cwd, provider: provider}
}

// judge is provider, transcribing each call it serves in the API mode: a verification prompt's.
// The caller never sees a judge's calls, so they are always transcribed here.
func (c *apiCalls) judge(provider ai.Provider) ai.Provider {
	if c == nil || provider == nil {
		return provider
	}
	return &transcribedJudge{Provider: provider, cwd: c.cwd}
}

// apiConversation is the transcript of one run's API-mode turns, opened at its first.
type apiConversation struct {
	cwd        string
	provider   ai.Provider
	transcript *apiTranscript
	// unwritable records that the transcript couldn't be opened, which was said once.
	unwritable bool
}

// observe writes ev, served by the runtime it names or else the one the provider streaming it
// serves, when transcribed says it is a call the environment's transcripts would otherwise miss.
func (c *apiConversation) observe(ev ai.Event) {
	if c == nil || c.unwritable {
		return
	}
	served := ev.Runtime
	if served == (api.Runtime{}) {
		served = c.provider.GetRuntime()
	}
	if !transcribed(ev, served) {
		return
	}
	if ev.Kind == ai.EventResult {
		usage := ev
		ev = textTurn(api.RoleAssistant, usage.Text, usage.Usage)
		ev.Model = usage.Model
	}
	if c.transcript == nil {
		transcript, err := startAPITranscript(uuid.NewString(), c.cwd, c.provider.GetModel(), nil, false)
		if err != nil {
			logger.Warnf("promptrun: the run's API-mode calls can't be transcribed: %v", err)
			c.unwritable = true
			return
		}
		c.transcript = transcript
	}
	if err := c.transcript.write(ev); err != nil {
		logger.Warnf("promptrun: transcribe the run's API-mode call: %v", err)
	}
}

// transcribed reports whether ev, served on runtime served, is written to the run's transcript: a
// turn or error served in the API mode, or the result of a CLI that keeps no transcript the
// environment sends, whose token counts are then the only record of its calls.
func transcribed(ev ai.Event, served api.Runtime) bool {
	switch ev.Kind {
	case ai.EventTurn, ai.EventError:
		return served.Mode == api.ModeAPI
	case ai.EventResult:
		return ev.Usage != nil && served.Mode.Kind() == "cli" && TranscriptSource(served) == ""
	}
	return false
}

// close ends the transcript, with runErr when the stream never said why the run failed.
func (c *apiConversation) close(runErr error) {
	if c == nil || c.transcript == nil {
		return
	}
	if err := c.transcript.close(failureOf(runErr)); err != nil {
		logger.Warnf("promptrun: close the transcript of the run's API-mode calls: %v", err)
	}
}

// transcribedJudge transcribes each call its provider serves in the API mode: what it was asked,
// and what it answered or why it failed.
type transcribedJudge struct {
	ai.Provider
	cwd string
}

func (j *transcribedJudge) Unwrap() ai.Provider { return j.Provider }

func (j *transcribedJudge) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	response, err := j.Provider.Execute(ctx, req)
	if j.Provider.GetRuntime().Mode == api.ModeAPI {
		if transcribeErr := j.transcribe(req, response, err); transcribeErr != nil {
			logger.Warnf("promptrun: transcribe a verification prompt's API-mode call: %v", transcribeErr)
		}
	}
	return response, err
}

func (j *transcribedJudge) transcribe(req ai.Request, response *ai.Response, callErr error) error {
	model := j.GetModel()
	if response != nil && response.Model != "" {
		model = response.Model
	}
	transcript, err := startAPITranscript(uuid.NewString(), j.cwd, model, nil, false)
	if err != nil {
		return err
	}
	for _, turn := range []struct {
		role api.MessageRole
		text string
	}{{api.RoleSystem, req.Prompt.System}, {api.RoleUser, req.Prompt.User}} {
		if turn.text == "" {
			continue
		}
		if err := transcript.write(textTurn(turn.role, turn.text, nil)); err != nil {
			return errors.Join(err, transcript.close(""))
		}
	}
	if response != nil && callErr == nil {
		usage := response.Usage
		if err := transcript.write(textTurn(api.RoleAssistant, answerText(response), &usage)); err != nil {
			return errors.Join(err, transcript.close(""))
		}
	}
	return transcript.close(failureOf(callErr))
}

// answerText is what a response answered: its text, or its structured output.
func answerText(response *ai.Response) string {
	if response.Text != "" || response.StructuredData == nil {
		return response.Text
	}
	data, err := json.Marshal(response.StructuredData)
	if err != nil {
		return ""
	}
	return string(data)
}

func textTurn(role api.MessageRole, text string, usage *ai.Usage) ai.Event {
	return ai.Event{Kind: ai.EventTurn, Usage: usage, Message: &api.Message{Role: role, Parts: []api.Part{{Type: api.PartText, Text: text}}}}
}

// failureOf is err's text, empty for none.
func failureOf(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
