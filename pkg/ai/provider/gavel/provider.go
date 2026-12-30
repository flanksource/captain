// Package gavel runs Claude agents in a caller's Gavel workspace.
package gavel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai/provider"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/gavel/sdk/agents"
)

type Connection struct {
	Client   agents.Client
	MCPToken string
}

type Config struct {
	Model     api.Model
	System    string
	Connect   func(context.Context) (Connection, error)
	OnRefusal func(context.Context, *agents.Error) error
}

type remote struct{ config Config }

func New(config Config) (api.StreamingProvider, error) {
	if config.Connect == nil {
		return nil, errors.New("missing Gavel connection source")
	}
	model, err := Resolve(config.Model)
	if err != nil {
		return nil, err
	}
	config.Model = model
	return &remote{config}, nil
}

func (p *remote) GetModel() string { return p.config.Model.Name }
func (p *remote) GetRuntime() api.Runtime {
	return api.RuntimeOf(p.config.Model.Provider, p.config.Model.Mode)
}

func checkOptions(m api.Model) error {
	switch {
	case len(m.Fallbacks) > 0:
		return errors.New("a Gavel session cannot have fallback models")
	case m.Temperature != nil:
		return errors.New("a Gavel session does not support temperature")
	case m.Effort != "":
		return errors.New("a Gavel session does not support reasoning effort")
	}
	return nil
}

func (p *remote) Execute(ctx context.Context, spec api.Spec) (*api.Response, error) {
	start := time.Now()
	events, err := p.ExecuteStream(ctx, spec)
	if err != nil {
		return nil, err
	}
	return provider.CoalesceStreamForRuntime(ctx, p.GetRuntime(), p.GetModel(), events, start)
}

func (p *remote) ExecuteStream(ctx context.Context, spec api.Spec) (<-chan api.Event, error) {
	expanded, err := spec.Expand()
	if err != nil {
		return nil, err
	}
	if err := checkOptions(expanded); err != nil {
		return nil, err
	}
	if expanded.Name != "" {
		model, err := Resolve(expanded)
		if err != nil {
			return nil, err
		}
		if model.Name != p.GetModel() {
			return nil, fmt.Errorf("requested model %q differs from Gavel session model %q", model.Name, p.GetModel())
		}
	}
	if len(spec.Prompt.Attachments) > 0 {
		return nil, errors.New("files cannot be attached to a Gavel session")
	}
	if len(spec.MCP) > 0 || len(spec.Tools) > 0 || spec.Setup != nil || spec.Sandbox != nil || spec.Workflow != nil || len(spec.Messages) > 0 || (spec.Permissions.Mode != "" && spec.Permissions.Mode != api.PermissionDefault) {
		return nil, errors.New("a Gavel session only accepts text prompts and default permissions")
	}
	conn, err := p.config.Connect(ctx)
	if err != nil {
		return nil, err
	}
	streamCtx, cancel := context.WithCancel(ctx)
	events, err := conn.Client.Stream(streamCtx, agents.Turn{
		SessionID: spec.SessionID, Model: p.GetModel(), System: strings.TrimSpace(p.config.System + "\n\n" + spec.Prompt.System),
		Prompt: spec.Prompt.User, MaxCostUSD: spec.Budget.Cost, MCPToken: conn.MCPToken,
	})
	if err != nil {
		cancel()
		var refused *agents.Error
		if errors.As(err, &refused) && p.config.OnRefusal != nil {
			if mapped := p.config.OnRefusal(ctx, refused); mapped != nil {
				return nil, mapped
			}
		}
		return nil, err
	}
	out := make(chan api.Event)
	go func() {
		defer cancel()
		defer close(out)
		for e := range events {
			ev := convert(e)
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			if ev.Kind == api.EventError {
				return
			}
		}
	}()
	return out, nil
}

func convert(e agents.Event) api.Event {
	ev := api.Event{Kind: api.EventKind(e.Kind), Text: e.Text, Tool: e.Tool, Input: e.Input,
		ToolCallID: e.ToolCallID, ParentToolCallID: e.ParentToolCallID, Success: e.Success,
		Error: e.Error, Reason: e.Reason, SessionID: e.SessionID, Model: e.Model, CostUSD: e.CostUSD}
	if len(e.Usage) > 0 {
		if err := json.Unmarshal(e.Usage, &ev.Usage); err != nil {
			return api.Event{Kind: api.EventError, Error: fmt.Sprintf("invalid Gavel usage: %v", err)}
		}
	}
	return ev
}
