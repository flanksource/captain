package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/clicky/task"
)

// resumeFallbackSuffix tells a run's fallback attempt from the resume that
// failed before it: both are filed, under one run id.
const resumeFallbackSuffix = "/resume-fallback"

// withResumeFallback attaches the render that starts a new session on
// Options.ResumeFallback. It renders only when the resume fails, since a render
// runs the prompt's input hooks.
func (rendered PromptRenderResult) withResumeFallback(ctx context.Context, invocation PromptInvocation, stdin string) (PromptRenderResult, error) {
	model := strings.TrimSpace(invocation.Options.ResumeFallback)
	if model == "" {
		return rendered, nil
	}
	if strings.TrimSpace(invocation.Options.Resume) == "" {
		return PromptRenderResult{}, errors.New("--resume-fallback names the model of the session that replaces a failed --resume; it needs --resume")
	}
	if _, err := api.ResolveModel(api.Model{Name: model}); err != nil {
		return PromptRenderResult{}, fmt.Errorf("invalid --resume-fallback %q: %w", model, err)
	}
	options := invocation.Options
	options.Model, options.Resume, options.ResumeFallback = model, "", ""
	values := context.WithoutCancel(ctx)
	rendered.resumeFallback = func() (PromptRenderResult, error) {
		fallback, err := renderPromptCLI(values, invocation.Reference, options, options.Vars, stdin)
		if err != nil {
			return PromptRenderResult{}, err
		}
		if fallback.ValidationError != "" {
			return PromptRenderResult{}, errors.New(fallback.ValidationError)
		}
		fallback.replacesResume = true
		return fallback.withCallerTools(invocation.Tools)
	}
	return rendered, nil
}

// admissionKey files this attempt of run runID.
func (rendered PromptRenderResult) admissionKey(runID string) string {
	if rendered.replacesResume {
		return runID + resumeFallbackSuffix
	}
	return runID
}

// replaceable reports whether a run that failed with err can be replaced by a
// new session: it was resuming one and produced nothing, so no work is
// repeated. A run that timed out or was stopped may still have been working.
func (rendered PromptRenderResult) replaceable(ctx context.Context, stream *runStream, answered bool, err error) bool {
	return err != nil && rendered.resumeFallback != nil && rendered.Input.SessionID != "" && !answered &&
		ctx.Err() == nil && !stream.wasStopped() && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, ai.ErrTimeout)
}

// startResumeFallback is the render that replaces the resume cause ended, shown
// on the same run.
func startResumeFallback(t *task.Task, stream *runStream, rendered PromptRenderResult, cause error) (PromptRenderResult, error) {
	fallback, err := rendered.resumeFallback()
	if err != nil {
		return PromptRenderResult{}, fmt.Errorf("resuming session %s: %w; rendering its fallback: %w", rendered.Input.SessionID, cause, err)
	}
	t.Warnf("session %s could not be resumed (%v); starting a new session on %s", rendered.Input.SessionID, cause, fallback.Model)
	stream.replaceSession(fallback)
	return fallback, nil
}

// replaceSession points the run at the session fallback starts.
func (s *runStream) replaceSession(fallback PromptRenderResult) {
	s.mu.Lock()
	s.resumeSession = ""
	s.run.SessionID, s.run.Model, s.run.Provider, s.run.Mode = "", fallback.Model, fallback.Provider, fallback.Mode
	s.run.Capabilities = chatCapabilitiesFor(fallback.Provider, fallback.Mode)
	s.publishEventLocked(runStreamEvent{name: "run", data: s.run})
	replaced := s.onReplace
	s.mu.Unlock()
	if replaced != nil {
		replaced(fallback)
	}
}

// isAnswer reports an event of the agent working, past which a run cannot be
// replaced by another without repeating that work.
func isAnswer(kind ai.EventKind) bool {
	switch kind {
	case ai.EventText, ai.EventThinking, ai.EventToolUse, ai.EventToolResult, ai.EventPermission:
		return true
	default:
		return false
	}
}
