package api

import (
	"context"
	"errors"
)

// ErrNoActiveTurn is what Steer and Interrupt wrap when the session is between
// turns: nothing was sent, so a caller may try another channel.
var ErrNoActiveTurn = errors.New("no active turn")

// Provider executes a single buffered model/agent call. Spec is the serializable
// request (model, prompt, budget, permissions, context, session).
type Provider interface {
	Execute(ctx context.Context, req Spec) (*Response, error)
	GetModel() string
	GetRuntime() Runtime
}

// StreamingProvider adds incremental streaming over the buffered Provider.
type StreamingProvider interface {
	Provider
	ExecuteStream(ctx context.Context, req Spec) (<-chan Event, error)
}

type ProviderUnwrapper interface {
	Unwrap() Provider
}

type InterruptibleProvider interface {
	Interrupt(context.Context) error
}

type SteerableProvider interface {
	Steer(context.Context, Spec) error
}

// PermissionSwitchableProvider changes the permission posture of a live session
// without restarting it, as early as its runtime allows: the claude agent
// switches the in-flight turn, while codex answers approvals under the new
// posture at once and hands it to Codex on the next turn.
type PermissionSwitchableProvider interface {
	SetPermissionMode(context.Context, PermissionMode) error
}

// ModelSwitchableProvider changes the model of a live session without
// restarting it. The claude agent uses it from its next response, codex from
// its next turn.
type ModelSwitchableProvider interface {
	SetModel(ctx context.Context, model string) error
}

type CloseableProvider interface {
	Close() error
}

// ToolCapableProvider is implemented by providers that can expose and execute
// the caller-supplied Config.Tools (rather than only the backend's built-in
// tools). Resolve it with ProviderAs[ToolCapableProvider] to check support
// before relying on Config.Tools being honoured.
type ToolCapableProvider interface {
	SupportsCallerTools() bool
}

func ProviderAs[T any](provider Provider) (T, bool) {
	for provider != nil {
		if capability, ok := any(provider).(T); ok {
			return capability, true
		}
		wrapper, ok := provider.(ProviderUnwrapper)
		if !ok {
			break
		}
		provider = wrapper.Unwrap()
	}
	var zero T
	return zero, false
}
