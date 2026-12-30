// Package openai implements Captain's direct OpenAI API adapter. The OpenAI
// SDK stays behind Captain's provider-neutral contracts, and every model turn
// is sent through the Responses API with stateless input history.
package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/observation"
	"github.com/flanksource/captain/pkg/ai/provider/internal/costcap"
	"github.com/flanksource/captain/pkg/api"

	openaisdk "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/responses"
)

const (
	maxToolTurns              = 16
	responsesDispatchBoundary = "openai.responses.create"
)

// Provider implements Captain's streaming API provider over OpenAI Responses.
type Provider struct {
	cfg    ai.Config
	client openaisdk.Client
	model  string
}

var _ ai.StreamingProvider = (*Provider)(nil)
var _ api.ToolCapableProvider = (*Provider)(nil)

// New constructs a direct OpenAI Responses provider.
func New(cfg ai.Config) (*Provider, error) {
	if cfg.Model.Provider != ai.OpenAI || cfg.Model.Mode != ai.ModeAPI {
		return nil, fmt.Errorf("openai provider requires the openai/api runtime, got %s", api.RuntimeIdentityOf(cfg.Model).Runtime())
	}
	if cfg.Model.Name == "" {
		return nil, fmt.Errorf("openai provider: model cannot be empty")
	}

	apiKey := cfg.APIKey
	if apiKey == "" {
		resolved, err := ai.ResolveAPIKey(ai.OpenAI, ai.ModeAPI)
		if err != nil {
			return nil, err
		}
		apiKey = resolved.Token
	}
	if apiKey == "" {
		return nil, fmt.Errorf("%w: openai provider has no API key (set OPENAI_API_KEY)", ai.ErrNoAPIKey)
	}

	requestTimeout, err := cfg.Budget.ParseRequestTimeout()
	if err != nil {
		return nil, err
	}
	opts := []option.RequestOption{option.WithAPIKey(apiKey)}
	if cfg.APIURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.APIURL))
	}
	if requestTimeout > 0 {
		opts = append(opts, option.WithHTTPClient(ai.RequestTimeoutClient(requestTimeout)))
	}
	return &Provider{cfg: cfg, client: openaisdk.NewClient(opts...), model: cfg.Model.Name}, nil
}

func (p *Provider) GetModel() string       { return p.model }
func (p *Provider) GetRuntime() ai.Runtime { return ai.RuntimeOf(ai.OpenAI, ai.ModeAPI) }

// SupportsCallerTools reports that Captain can expose and execute caller tools
// in-process for this provider.
func (p *Provider) SupportsCallerTools() bool { return true }

// Execute collects the streaming implementation into Captain's buffered
// response, binding structured JSON into the caller's Go target when present.
func (p *Provider) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	start := time.Now()
	events, err := p.ExecuteStream(ctx, req)
	if err != nil {
		return nil, err
	}

	var text strings.Builder
	var result *ai.Event
	for event := range events {
		switch event.Kind {
		case ai.EventText:
			text.WriteString(event.Text)
		case ai.EventError:
			if streamErr, ok := event.Raw.(error); ok {
				err := fmt.Errorf("openai responses: %w", streamErr)
				// A run its cost cap stopped has no answer, but what it spent rides
				// back with the error.
				if errors.Is(err, ai.ErrBudgetExceeded) && event.Usage != nil {
					return &ai.Response{
						Model: p.model, Runtime: p.GetRuntime(), Usage: *event.Usage,
						CostUSD: event.CostUSD, Duration: time.Since(start),
					}, err
				}
				return nil, err
			}
			return nil, fmt.Errorf("openai responses: %s", event.Error)
		case ai.EventResult:
			copy := event
			result = &copy
		}
	}
	if result == nil {
		return nil, fmt.Errorf("openai responses stream closed without a result")
	}

	out := &ai.Response{
		Text:         text.String(),
		Model:        p.model,
		Runtime:      p.GetRuntime(),
		CostUSD:      result.CostUSD,
		Duration:     time.Since(start),
		Raw:          result.Raw,
		ToolApproval: result.ToolApproval,
	}
	if result.Usage != nil {
		out.Usage = *result.Usage
	}
	if len(result.StructuredData) > 0 {
		if req.Prompt.Schema != nil {
			if err := json.Unmarshal(result.StructuredData, req.Prompt.Schema); err != nil {
				return nil, fmt.Errorf("%w: %v", ai.ErrSchemaValidation, err)
			}
			out.StructuredData = req.Prompt.Schema
			out.Text = ""
		} else {
			out.StructuredData = result.StructuredData
			out.Text = string(result.StructuredData)
		}
	}
	return out, nil
}

// ExecuteStream starts a Responses API run and drives any model/function loop
// locally, emitting Captain's provider-neutral lifecycle events.
func (p *Provider) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	prepared, err := p.prepare(req)
	if err != nil {
		return nil, err
	}

	out := make(chan ai.Event, 16)
	go func() {
		defer close(out)
		var spent spend
		if err := p.run(ctx, req, prepared, out, &spent); err != nil {
			failure := ai.Event{Kind: ai.EventError, Error: err.Error(), Model: p.model, Raw: err}
			// A failure after a response was paid for keeps what it cost.
			if spent.responses > 0 {
				failure.Usage = &spent.usage
				failure.CostUSD = ai.PriceUsage(ai.OpenAI, p.model, spent.usage, 0).Total()
			}
			emit(ctx, out, failure)
		}
	}()
	return out, nil
}

// spend is the usage of every response a run received.
type spend struct {
	usage     ai.Usage
	responses int
}

func (p *Provider) run(ctx context.Context, req ai.Request, state *requestState, out chan<- ai.Event, spent *spend) error {
	usageComplete := true
	limit := costcap.New(req.Budget, p.cfg.Budget, ai.OpenAI, p.model)
	for _, message := range requestTurns(req) {
		p.emitTurn(ctx, out, message, nil)
	}
	if state.resume != nil {
		outputs, err := p.resumeCalls(ctx, state.resume, state, out)
		if err != nil {
			return err
		}
		state.history = append(state.history, outputs...)
		state.resume = nil
	}
	for turn := 0; turn < maxToolTurns; turn++ {
		if err := limit.Check(spent.usage); err != nil {
			return err
		}
		state.params.Input.OfInputItemList = state.history
		response, err := p.streamResponse(ctx, state.params, req.Prompt.HasSchema(), out)
		if err != nil {
			return err
		}
		spent.responses++
		var replyUsage *ai.Usage
		if response.JSON.Usage.Valid() {
			used := responseUsage(response.Usage)
			replyUsage = &used
			spent.usage = addUsage(spent.usage, used)
		} else {
			usageComplete = false
		}
		reply, err := responseTurn(response.Output)
		if err != nil {
			return err
		}
		p.emitTurn(ctx, out, reply, replyUsage)
		usage := spent.usage

		output, err := responseOutputParams(response.Output)
		if err != nil {
			return err
		}
		state.history = append(state.history, output...)
		calls := functionCalls(response.Output)
		if len(calls) == 0 {
			if refusal := responseRefusal(response.Output); refusal != "" {
				return fmt.Errorf("openai response refused: %s", refusal)
			}
			var structured json.RawMessage
			if req.Prompt.HasSchema() {
				structured = json.RawMessage(response.OutputText())
				if !json.Valid(structured) {
					return fmt.Errorf("%w: OpenAI returned invalid structured JSON", ai.ErrSchemaValidation)
				}
			}
			cost := observedResponseUsage(ctx, usage, usageComplete, p.model)
			emit(ctx, out, ai.Event{
				Kind: ai.EventResult, Success: true, Usage: &usage, CostUSD: cost,
				Model: p.model, StructuredData: structured, Raw: response,
			})
			return nil
		}

		outputs, approval, err := p.resolveCalls(ctx, req, state, response, calls, out)
		if err != nil {
			return err
		}
		if approval != nil {
			cost := observedResponseUsage(ctx, usage, usageComplete, p.model)
			emit(ctx, out, ai.Event{
				Kind: ai.EventResult, Success: true, Usage: &usage, CostUSD: cost,
				Model: p.model, ToolApproval: approval, Raw: response,
			})
			return nil
		}
		state.history = append(state.history, outputs...)
	}
	return fmt.Errorf("openai responses exceeded the %d-turn tool limit", maxToolTurns)
}

func (p *Provider) streamResponse(ctx context.Context, params responses.ResponseNewParams, structured bool, out chan<- ai.Event) (*responses.Response, error) {
	effort := string(params.Reasoning.Effort)
	observation.RecordReasoningDispatch(ctx, responsesDispatchBoundary, effort != "", effort)
	stream := p.client.Responses.NewStreaming(ctx, params)
	defer stream.Close()

	var completed *responses.Response
	for stream.Next() {
		event := stream.Current()
		switch value := event.AsAny().(type) {
		case responses.ResponseTextDeltaEvent:
			if !structured && value.Delta != "" {
				if !emit(ctx, out, ai.Event{Kind: ai.EventText, Text: value.Delta, Model: p.model}) {
					return nil, ctx.Err()
				}
			}
		case responses.ResponseReasoningSummaryTextDeltaEvent:
			if value.Delta != "" {
				if !emit(ctx, out, ai.Event{Kind: ai.EventThinking, Text: value.Delta, Model: p.model}) {
					return nil, ctx.Err()
				}
			}
		case responses.ResponseCompletedEvent:
			response := value.Response
			completed = &response
		case responses.ResponseFailedEvent:
			return nil, responseFailure(value.Response)
		case responses.ResponseIncompleteEvent:
			return nil, responseFailure(value.Response)
		case responses.ResponseErrorEvent:
			return nil, fmt.Errorf("OpenAI %s: %s", value.Code, value.Message)
		}
	}
	if err := stream.Err(); err != nil {
		return nil, p.normalizeError(ctx, err)
	}
	if completed == nil {
		return nil, fmt.Errorf("OpenAI Responses API stream closed before response.completed")
	}
	return completed, nil
}

func observedResponseUsage(ctx context.Context, usage ai.Usage, complete bool, model string) float64 {
	if !complete {
		observation.RecordUsage(ctx, nil)
	} else {
		observation.RecordUsage(ctx, &usage)
	}
	return ai.PriceUsage(ai.OpenAI, model, usage, 0).Total()
}

func (p *Provider) normalizeError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%w: %v", ai.ErrTimeout, ctx.Err())
	}
	return fmt.Errorf("OpenAI Responses API: %w", err)
}

func responseFailure(response responses.Response) error {
	if response.Error.Message != "" {
		return fmt.Errorf("OpenAI %s: %s", response.Error.Code, response.Error.Message)
	}
	if response.IncompleteDetails.Reason != "" {
		return fmt.Errorf("OpenAI response incomplete: %s", response.IncompleteDetails.Reason)
	}
	if response.Status != "" {
		return fmt.Errorf("OpenAI response ended with status %s", response.Status)
	}
	return fmt.Errorf("OpenAI response failed")
}

func responseUsage(value responses.ResponseUsage) ai.Usage {
	cached := int(value.InputTokensDetails.CachedTokens)
	reasoning := int(value.OutputTokensDetails.ReasoningTokens)
	return ai.Usage{
		InputTokens:     ai.NetInputTokens(int(value.InputTokens), cached),
		OutputTokens:    ai.NetOutputTokens(int(value.OutputTokens), reasoning),
		ReasoningTokens: reasoning,
		CacheReadTokens: cached,
	}
}

func addUsage(left, right ai.Usage) ai.Usage {
	return ai.Usage{
		InputTokens:      left.InputTokens + right.InputTokens,
		OutputTokens:     left.OutputTokens + right.OutputTokens,
		ReasoningTokens:  left.ReasoningTokens + right.ReasoningTokens,
		CacheReadTokens:  left.CacheReadTokens + right.CacheReadTokens,
		CacheWriteTokens: left.CacheWriteTokens + right.CacheWriteTokens,
	}
}

func emit(ctx context.Context, out chan<- ai.Event, event ai.Event) bool {
	select {
	case out <- event:
		return true
	case <-ctx.Done():
		return false
	}
}
