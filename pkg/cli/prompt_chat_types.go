package cli

import (
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/session/deliver"
)

type ChatCapabilities = chat.Capabilities

type ChatQueuedMessage = chat.Message

type ChatStateFrame struct {
	TurnID              string              `json:"turnId,omitempty"`
	RunID               string              `json:"runId"`
	SessionID           string              `json:"sessionId,omitempty"`
	Status              string              `json:"status"`
	Turn                int                 `json:"turn"`
	Capabilities        ChatCapabilities    `json:"capabilities"`
	Queued              []ChatQueuedMessage `json:"queued,omitempty"`
	DiscardedMessageIDs []string            `json:"discardedMessageIds,omitempty"`
	Summary             *PromptRunSummary   `json:"summary,omitempty"`
	// PermissionMode is the posture the run is currently in; PermissionModes are
	// the postures its runtime honours.
	PermissionMode  api.PermissionMode   `json:"permissionMode,omitempty"`
	PermissionModes []api.PermissionMode `json:"permissionModes,omitempty"`
	// Model is the model the run answers with now.
	Model string `json:"model,omitempty"`
}

type PromptRunFrame struct {
	RunID string `json:"runId"`
	Name  string `json:"name,omitempty"`
	// Prompt is the text the run starts with; the stream carries only what follows.
	Prompt       string           `json:"prompt,omitempty"`
	StartedAt    time.Time        `json:"startedAt,omitzero"`
	SessionID    string           `json:"sessionId,omitempty"`
	Status       string           `json:"status"`
	Chat         bool             `json:"chat"`
	Model        string           `json:"model,omitempty"`
	Provider     string           `json:"provider,omitempty"`
	Mode         string           `json:"mode,omitempty"`
	Capabilities ChatCapabilities `json:"capabilities"`
}

type ChatMessageRequest struct {
	Delivery       string     `json:"delivery,omitempty"`
	ExpectedTurnID string     `json:"expectedTurnId,omitempty"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	Text           string     `json:"text"`
	MessageID      string     `json:"messageId,omitempty"`
	// Model selects the model of a resumed chat run. A message sent to an
	// external process runs on its current model, so one naming any other model
	// is refused with a 409 before it is sent.
	Model string `json:"model,omitempty"`
	Mode  string `json:"mode,omitempty"`
	// PermissionMode selects the posture of a resumed or attached chat run.
	// A message sent to an external process runs under its current posture, so
	// one naming any other posture is refused with a 409 before it is sent.
	PermissionMode api.PermissionMode `json:"permissionMode,omitempty"`
	// Worktree is how a resumed session continues once its worktree and its
	// branch are both gone; a resume without it is refused with the
	// recoveries it may choose.
	Worktree WorktreeRecovery `json:"worktree,omitempty"`
}

// WorktreeRecovery recreates a session worktree whose branch is gone, at its
// original path so the provider still finds the session it filed there.
type WorktreeRecovery string

const (
	// WorktreeRecoveryNew starts the branch afresh from the repository's HEAD.
	WorktreeRecoveryNew WorktreeRecovery = "new"
	// WorktreeRecoveryHead restores the branch at the commit the worktree last
	// had, while that commit still exists.
	WorktreeRecoveryHead WorktreeRecovery = "head"
)

// WorktreeUnavailable is the `worktree` field of the 409 a resume answers when
// its worktree cannot be recreated as it was: what stood there, and the
// recoveries a retry may name in ChatMessageRequest.Worktree.
type WorktreeUnavailable struct {
	Path       string             `json:"path"`
	Branch     string             `json:"branch"`
	Head       string             `json:"head,omitempty"`
	Recoveries []WorktreeRecovery `json:"recoveries"`
}

type ChatPermissionModeRequest struct {
	Mode api.PermissionMode `json:"mode"`
}

type ChatPermissionModeResponse struct {
	RunID          string             `json:"runId"`
	PermissionMode api.PermissionMode `json:"permissionMode"`
}

type ChatModelRequest struct {
	Model string `json:"model"`
}

type ChatModelResponse struct {
	RunID string `json:"runId"`
	Model string `json:"model"`
}

type ChatMessageResponse struct {
	RunID        string           `json:"runId,omitempty"`
	MessageID    string           `json:"messageId"`
	Status       string           `json:"status"`
	Channel      deliver.Channel  `json:"channel,omitempty"`
	Capabilities ChatCapabilities `json:"capabilities"`
}

type ChatInterruptResponse struct {
	Status              string   `json:"status"`
	DiscardedMessageIDs []string `json:"discardedMessageIds,omitempty"`
}

// chatCapabilitiesForRuntime reads the provider×mode cell rather than restating
// it. This was an eleven-way switch that duplicated
// registry.ModeCapabilities{Streaming,Resume,Interrupt,Steer} and could drift
// from the adapters it described.
func chatCapabilitiesForRuntime(provider *api.ModelProvider, mode api.RuntimeMode) ChatCapabilities {
	if provider == nil {
		return ChatCapabilities{}
	}
	caps, known := provider.Caps(mode)
	if !known {
		return ChatCapabilities{}
	}
	return ChatCapabilities{
		Interrupt: caps.Interrupt,
		Steer:     caps.Steer,
		// A follow-up turn needs an interruptible, resumable session: the local
		// transports that only resume can continue, but not mid-turn.
		FollowUp:          caps.Interrupt && caps.Resume,
		Resume:            caps.Resume,
		SetPermissionMode: caps.SetPermissionMode,
		SetModel:          caps.SetModel,
	}
}

// personCapabilities is what the person may do with a chat on the runtime: its
// capabilities, less the controls the run's tool permissions deny them.
func personCapabilities(provider *api.ModelProvider, mode api.RuntimeMode, tools api.Tools) ChatCapabilities {
	capabilities := chatCapabilitiesForRuntime(provider, mode)
	capabilities.SetPermissionMode = capabilities.SetPermissionMode && tools.AllowsPersonControl(provider, api.ToolSetPermissionMode)
	capabilities.SetModel = capabilities.SetModel && tools.AllowsPersonControl(provider, api.ToolSetModel)
	return capabilities
}

// renderedCapabilities is personCapabilities for a run that has yet to start.
func renderedCapabilities(rendered PromptRenderResult) ChatCapabilities {
	p, _ := api.ProviderByName(rendered.Provider)
	return personCapabilities(p, api.RuntimeMode(rendered.Mode), rendered.Input.Permissions.Tools)
}

// chatCapabilitiesFor resolves the runtime from a rendered result's provider and
// mode strings.
func chatCapabilitiesFor(provider, mode string) ChatCapabilities {
	p, _ := api.ProviderByName(provider)
	return chatCapabilitiesForRuntime(p, api.RuntimeMode(mode))
}
