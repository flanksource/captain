package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/promptrun"
)

// errTurnInterrupted ends the generate loop of a turn the person interrupted,
// so nothing goes on to check it.
var errTurnInterrupted = errors.New("the turn was interrupted")

// workflowTurn runs one turn of a chat with a workflow through promptrun.Run on
// the chat's own provider: the agent answers, then the workflow checks and
// commits, retrying within the turn as a plain run does. A failing check is the
// turn's result, not an error, so the person can say how to fix it.
func (c *chatSession) workflowTurn(ctx context.Context, turn int, req ai.Request) (chatTurn, error) {
	if req.Budget.Cost > 0 {
		spent := c.spentUSD()
		if spent >= req.Budget.Cost {
			return chatTurn{}, fmt.Errorf("%w: spent $%.4f of $%.4f budget", ai.ErrBudgetExceeded, spent, req.Budget.Cost)
		}
		req.Budget.Cost -= spent
	}
	rendered := c.rendered
	rendered.Input = req
	rec, err := promptRecording(context.WithoutCancel(ctx), c.recording(rendered, c.turnRunID(turn)))
	if err != nil {
		return chatTurn{}, err
	}
	provider := &turnProvider{StreamingProvider: c.streamer, interrupted: func() bool { return c.turnInterrupted(turn) }}
	if rec != nil {
		rec.Outcome = func(result promptrun.Result, runErr error, stopped bool) (promptrun.Outcome, error) {
			outcome, err := promptrun.DefaultOutcome(result, runErr, stopped)
			if c.turnInterrupted(turn) || c.stream.wasStopped() {
				outcome.State, outcome.Phase = database.PromptRunStateCancelled, database.PromptRunPhaseFinished
			}
			return outcome, err
		}
	}
	// The same default the turn's own context has: a run refuses to go unbounded.
	timeout := c.timeout
	if timeout <= 0 {
		timeout = defaultRunTimeout
	}
	// The chat gave its provider every tool when it started.
	spec, config := req, rendered.Config
	spec.Tools, config.Tools = nil, nil
	var delivered bool
	run, runErr := promptrun.Run(ctx, promptrun.Input{
		Resolved: promptResolution(rendered, spec), Config: config, Provider: provider,
		Record: rec, Timeout: timeout,
		OnEvent: func(iteration int, event ai.Event) {
			if event.Kind == ai.EventError && event.Error == errTurnInterrupted.Error() {
				return
			}
			if !delivered && event.Kind != ai.EventTurnStart {
				delivered = true
				c.markRunning(event.SessionID)
			}
			if event.SessionID != "" {
				c.rememberSession(event.SessionID)
			}
			c.acc.handle(iteration, event)
		},
	})
	result := chatTurn{Delivered: delivered, Interrupted: c.turnInterrupted(turn), Recorded: true}
	c.clearInterrupted(turn)
	result.Summary = c.workflowSummary(run)
	if err := c.noteRecorded(run.PromptRunID, rec); err != nil {
		return result, errors.Join(runErr, err)
	}
	if runErr != nil && !result.Interrupted {
		result.Summary.Success, result.Summary.Error = false, runErr.Error()
		return result, runErr
	}
	return result, nil
}

// charge adds a turn's tokens and cost to the chat's and returns the totals.
func (c *chatSession) charge(usage ai.Usage, cost float64) (ai.Usage, float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.used, c.spent = c.used.Add(usage), c.spent+cost
	return c.used, c.spent
}

// workflowSummary is the chat so far: this turn's verdict, and the tokens and
// cost of every turn.
func (c *chatSession) workflowSummary(run promptrun.Result) PromptRunSummary {
	used, spent := c.charge(run.Usage, run.CostUSD)
	runtime := c.provider.GetRuntime()
	return PromptRunSummary{
		RunID: c.runID, SessionID: firstNonEmpty(run.SessionID, c.sessionID()),
		Model: firstNonEmpty(run.Model, c.provider.GetModel()), Provider: runtime.Provider, Mode: string(runtime.Mode),
		InputTokens: used.InputTokens, OutputTokens: used.OutputTokens, CostUSD: spent,
		Duration: time.Since(c.startedAt).Round(time.Millisecond).String(),
		Success:  run.Passed, Error: promptrun.FailureDetail(run.Verdicts),
	}
}

func (c *chatSession) spentUSD() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.spent
}

// turnInterrupted reports whether the person interrupted the turn, from the
// moment they asked rather than once the provider confirmed.
func (c *chatSession) turnInterrupted(turn int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interruptedTurn == turn || (c.state.Turn == turn && c.state.Status == "interrupting")
}

func (c *chatSession) clearInterrupted(turn int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.interruptedTurn == turn {
		c.interruptedTurn = 0
	}
}

// turnProvider is the chat's provider for one turn. An interrupted turn ends
// in an error, which stops the generate loop before its checks and retries.
type turnProvider struct {
	ai.StreamingProvider
	interrupted func() bool
}

func (p *turnProvider) Unwrap() api.Provider { return p.StreamingProvider }

func (p *turnProvider) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	if p.interrupted() {
		return nil, errTurnInterrupted
	}
	events, err := p.StreamingProvider.ExecuteStream(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan ai.Event)
	send := func(event ai.Event) {
		select {
		case out <- event:
		case <-ctx.Done():
		}
	}
	go func() {
		defer close(out)
		for event := range events {
			send(event)
		}
		if p.interrupted() {
			send(ai.Event{Kind: ai.EventError, Error: errTurnInterrupted.Error()})
		}
	}()
	return out, nil
}
