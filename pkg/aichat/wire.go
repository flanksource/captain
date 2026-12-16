// Package aichat implements the transport-facing AI SDK v6 chat protocol.
package aichat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
)

// ChatRequest is the body posted by the AI SDK DefaultChatTransport.
type ChatRequest struct {
	Explicit        api.FieldPresence       `json:"-"`
	ID              string                  `json:"id,omitempty"`
	Trigger         string                  `json:"trigger,omitempty"`
	SendNow         bool                    `json:"sendNow,omitempty"`
	MessageID       string                  `json:"messageId,omitempty"`
	Messages        []UIMessage             `json:"messages"`
	Model           string                  `json:"model,omitempty"`
	Runtime         *api.Model              `json:"runtime,omitempty"`
	ReasoningEffort api.Effort              `json:"reasoningEffort,omitempty"`
	Temperature     *float64                `json:"temperature,omitempty"`
	Budget          api.Budget              `json:"budget,omitempty"`
	ToolPreferences api.ToolPreferences     `json:"toolPreferences,omitempty"`
	PermissionMode  api.PermissionMode      `json:"permissionMode,omitempty"`
	Presets         []string                `json:"presets,omitempty"`
	RuntimeProfile  string                  `json:"runtimeProfile,omitempty"`
	ToolApproval    *api.ToolApprovalResume `json:"-"`

	Context      string            `json:"context,omitempty"`
	ContextItems []ChatContextItem `json:"contextItems,omitempty"`

	ThreadID          string `json:"threadId,omitempty"`
	ProviderSessionID string `json:"providerSessionId,omitempty"`

	abandonmentMarkers []UIPart
}

func (r *ChatRequest) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if _, exists := fields["toolApproval"]; exists {
		return fmt.Errorf("toolApproval is server-owned; resolve approvals through the Captain session approval endpoint")
	}
	type wireChatRequest ChatRequest
	var decoded wireChatRequest
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = ChatRequest(decoded)
	return r.captureSettings(fields)
}

// ChatContextItem carries app-owned structured state alongside its readable label.
type ChatContextItem struct {
	ID      string            `json:"id,omitempty"`
	Type    string            `json:"type,omitempty"`
	Label   string            `json:"label,omitempty"`
	Fields  map[string]string `json:"fields,omitempty"`
	Payload json.RawMessage   `json:"payload,omitempty"`
}

// UIMessage is the AI SDK v6 message wire shape.
type UIMessage struct {
	ID       string           `json:"id,omitempty"`
	Role     string           `json:"role"`
	Parts    []UIPart         `json:"parts"`
	TurnID   string           `json:"turnId,omitempty"`
	Metadata *MessageMetadata `json:"metadata,omitempty"`
}

// UIPart models the input part variants Captain consumes.
type UIPart struct {
	Type string `json:"type"`
	Text string `json:"text,omitempty"`

	MediaType    string `json:"mediaType,omitempty"`
	URL          string `json:"url,omitempty"`
	Filename     string `json:"filename,omitempty"`
	AttachmentID string `json:"attachmentId,omitempty"`

	ToolName   string          `json:"toolName,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	State      string          `json:"state,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	ErrorText  string          `json:"errorText,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Approval   *Approval       `json:"approval,omitempty"`

	ToolMetadata *ToolMetadata `json:"toolMetadata,omitempty"`
}

// ToolMetadata is the AI SDK v6 toolMetadata object Captain attaches to a tool
// part. ParentToolCallID names the Agent call whose subagent made the call.
type ToolMetadata struct {
	ParentToolCallID string `json:"parentToolCallId,omitempty"`
}

func toolMetadataOf(event api.Event) *ToolMetadata {
	if event.ParentToolCallID == "" {
		return nil
	}
	return &ToolMetadata{ParentToolCallID: event.ParentToolCallID}
}

// subagentUnfinished is the error a subagent's tool call is closed with when the
// parent turn ends first: the stream it was reported on carries nothing more.
const subagentUnfinished = "subagent did not finish before the turn ended"

// Approval is the AI SDK tool approval envelope attached to a tool UI part.
type Approval struct {
	ID       string `json:"id"`
	Approved *bool  `json:"approved,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// IsTool reports whether the part is a static or dynamic tool part.
func (p UIPart) IsTool() bool {
	return p.Type == "dynamic-tool" || strings.HasPrefix(p.Type, "tool-")
}

func (p UIPart) isSubagentTool() bool {
	return p.IsTool() && p.ToolMetadata != nil && p.ToolMetadata.ParentToolCallID != ""
}

// EffectiveToolName returns a dynamic tool's explicit name or a static tool's type suffix.
func (p UIPart) EffectiveToolName() string {
	if p.ToolName != "" {
		return p.ToolName
	}
	name, ok := strings.CutPrefix(p.Type, "tool-")
	if !ok {
		return ""
	}
	return name
}

// ModelCatalogResponse reuses Captain's canonical frontend model catalog rows.
type ModelCatalogResponse = []ai.ModelInfo

// ModelCatalogEntry is Captain's canonical frontend model catalog row.
type ModelCatalogEntry = ai.ModelInfo

// ToolCatalogResponse reuses Captain's canonical frontend tool catalog.
type ToolCatalogResponse = tools.ToolCatalog

// ToolCatalogEntry is Captain's canonical frontend tool catalog row.
type ToolCatalogEntry = tools.ToolCatalogEntry
