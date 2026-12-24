package session

import (
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/claude/tools"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/segmentio/encoding/json"
)

// TranscriptParserVersion identifies the persisted transcript projection shape.
// Consumers that parse a complete source use it when registering that source so
// the monitor resumes from the recorded offset instead of replaying old events.
const TranscriptParserVersion = 9

// Session is the unified session aggregate. It is the single source of truth the
// history/sessions commands render, the viewer consumes, and the chat/live
// surfaces project from.
type Session struct {
	ID                string `json:"id"`
	ProviderSessionID string `json:"providerSessionId,omitempty"`
	Revision          int64  `json:"revision"`
	LifecycleStatus   string `json:"lifecycleStatus,omitempty"`
	ActivityState     string `json:"activityState,omitempty"`
	HealthState       string `json:"healthState,omitempty"`
	StateReason       string `json:"stateReason,omitempty"`
	Source            string `json:"source,omitempty"` // "claude" | "codex"
	Project           string `json:"project,omitempty"`
	CWD               string `json:"cwd,omitempty"`
	Slug              string `json:"slug,omitempty"`
	Title             string `json:"title,omitempty"`
	// Name is the title the user assigned (Claude's /rename). Unlike Title it is
	// never derived, so listings can rank it above the initial prompt.
	Name          string `json:"name,omitempty"`
	InitialPrompt string `json:"initialPrompt,omitempty"`
	// InputMetadata is InitialPrompt parsed, when a host wrote it as XML fields
	// (a <task-notification>, a slash command) rather than prose.
	InputMetadata *InputMetadata `json:"inputMetadata,omitempty"`
	Version       string         `json:"version,omitempty"`
	// Provider is the session's provider label (a family key for agent-backed
	// sessions, or "captain"/"multi-model" for captain's own). ModelMode is the
	// mechanism the latest model call ran on; ExecutionMode is the prompt RUN mode
	// and is a different concept.
	Provider      string          `json:"provider,omitempty"`
	ModelMode     api.RuntimeMode `json:"modelMode,omitempty"`
	ExecutionMode api.RuntimeMode `json:"executionMode,omitempty"`
	Model         string          `json:"model,omitempty"` // primary model
	// An identity, not an api.Model: Model.Provider is json:"-", so serializing the
	// model would hide which runtime the session is bound to.
	Runtime         *api.RuntimeIdentity `json:"runtime,omitempty"`
	ForkedFrom      string               `json:"forkedFrom,omitempty"`
	ReasoningEffort string               `json:"reasoningEffort,omitempty"`
	// PermissionMode is the last permission posture the transcript recorded.
	PermissionMode api.PermissionMode `json:"permissionMode,omitempty"`
	HistoryFile    string             `json:"historyFile,omitempty"`

	Git       GitState   `json:"git,omitempty"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`

	Usage     api.Usage         `json:"usage,omitempty"`
	Cost      api.Cost          `json:"cost,omitempty"`
	ToolCosts api.Costs         `json:"toolCosts,omitempty"` // per-model breakdown
	Context   *api.ContextUsage `json:"context,omitempty"`
	Budget    *Budget           `json:"budget,omitempty"`

	Capabilities Capabilities `json:"capabilities,omitempty"`
	Events       []Event      `json:"events,omitempty"`
	Turns        []Turn       `json:"turns,omitempty"`

	Root   *Agent   `json:"root,omitempty"`   // agent hierarchy tree
	Agents []*Agent `json:"agents,omitempty"` // flat index (root first)

	Messages  []Message         `json:"messages,omitempty"`
	Requests  []Request         `json:"requests,omitempty"`
	Window    *TranscriptWindow `json:"window,omitempty"`
	Files     ChangedFiles      `json:"files,omitempty"`
	Todos     []tools.TodoItem  `json:"todos,omitempty"`
	Plan      *Plan             `json:"plan,omitempty"`
	Approvals ApprovalStats     `json:"approvals,omitempty"`
	Health    []Health          `json:"health,omitempty"`
	Live      *LiveProcess      `json:"live,omitempty"`
	// Hook is captain-hook's state file for the session, when one exists.
	Hook *LiveHook `json:"hook,omitempty"`

	// Prompt is the spec the captain-launched run executed (the prompt run's
	// rendered spec), attached from the persistent store; nil for external sessions.
	Prompt json.RawMessage `json:"prompt,omitempty"`
	// PromptRunMetadata is how that spec was resolved — its layer trace,
	// provenance, warnings and runtime catalog selections — as the run recorded it.
	PromptRunMetadata map[string]any `json:"promptRunMetadata,omitempty"`

	// StructuredOutput is the decoded object returned by a schema-constrained
	// prompt run. Messages retain the JSON text for transcript compatibility.
	StructuredOutput map[string]any `json:"structuredOutput,omitempty"`
	Verifications    []Verification `json:"verifications,omitempty"`

	// AwaitingInput holds the questions the last turn left unanswered.
	AwaitingInput *AwaitingInput `json:"awaitingInput,omitempty"`
}

type Verification struct {
	Iteration int              `json:"iteration"`
	Report    api.VerifyReport `json:"report"`
}

// TranscriptWindow records the session's real transcript size when Messages
// and Events hold only a slice of it (see --offset/--limit/--tail). Without it
// a bounded view would report the window's size as the session's own totals.
type TranscriptWindow struct {
	Messages  int `json:"messages"`
	Events    int `json:"events"`
	ToolCalls int `json:"toolCalls"`
}

// GitState is the git/workflow state captured for a session.
type GitState struct {
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit,omitempty"` // codex transcripts
	Worktree string `json:"worktree,omitempty"`
	Diff     string `json:"diff,omitempty"`
}

// Agent is one node in the session's agent hierarchy. The root node represents
// the top-level session; children are sub-agents (Task/Agent spawns).
type Agent struct {
	ID          string    `json:"id,omitempty"`
	ParentID    string    `json:"parentId,omitempty"`
	Type        string    `json:"type,omitempty"` // agentType (from meta.json)
	Desc        string    `json:"desc,omitempty"` // task description
	IsRoot      bool      `json:"isRoot,omitempty"`
	HistoryFile string    `json:"historyFile,omitempty"`
	Children    []*Agent  `json:"children,omitempty"`
	Usage       api.Usage `json:"usage,omitempty"`
	Cost        api.Cost  `json:"cost,omitempty"`
}

// Budget is the latest budget state observed in the transcript.
type Budget struct {
	Used      float64    `json:"used,omitempty"`
	Total     float64    `json:"total,omitempty"`
	Remaining float64    `json:"remaining,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

// Capabilities is the session-level discovery state surfaced by Claude Code.
type Capabilities struct {
	Tools             []string `json:"tools,omitempty"`
	PendingMCPServers []string `json:"pendingMcpServers,omitempty"`
	Agents            []string `json:"agents,omitempty"`
	Skills            []string `json:"skills,omitempty"`
}

// Event is a non-message transcript event captured at session or turn scope.
type Event struct {
	Type      string         `json:"type"`
	Scope     string         `json:"scope,omitempty"`
	TurnID    string         `json:"turnId,omitempty"`
	Timestamp *time.Time     `json:"timestamp,omitempty"`
	UUID      string         `json:"uuid,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Turn groups user/assistant messages, tool calls, usage, cost, and contextual
// state for one model turn.
type Turn struct {
	ID              string            `json:"id"`
	Status          string            `json:"status,omitempty"`
	AgentID         string            `json:"agentId,omitempty"`
	Index           int               `json:"index"`
	StartedAt       *time.Time        `json:"startedAt,omitempty"`
	EndedAt         *time.Time        `json:"endedAt,omitempty"`
	StopReason      string            `json:"stopReason,omitempty"`
	Model           string            `json:"model,omitempty"`
	ModelProvider   string            `json:"modelProvider,omitempty"`
	Mode            string            `json:"mode,omitempty"`
	ReasoningEffort string            `json:"reasoningEffort,omitempty"`
	MessageIDs      []string          `json:"messageIds,omitempty"`
	Usage           api.Usage         `json:"usage,omitempty"`
	Cost            api.Cost          `json:"cost,omitempty"`
	Context         *api.ContextUsage `json:"context,omitempty"`
	Budget          *Budget           `json:"budget,omitempty"`
	EventCount      int               `json:"eventCount,omitempty"`
	Events          []Event           `json:"events,omitempty"`
}

// TurnSummaries preserves counts without retaining the transcript's event payloads.
func TurnSummaries(turns []Turn) []Turn {
	result := slices.Clone(turns)
	for i := range result {
		if result[i].Events != nil {
			result[i].EventCount = len(result[i].Events)
			result[i].Events = nil
		}
	}
	return result
}

// ChangedFiles is the read/write file set aggregated across a session,
// distinguishing reads from writes (the review's changed-files gap).
type ChangedFiles struct {
	Read    []string `json:"read,omitempty"`
	Written []string `json:"written,omitempty"`
}

// PlanEventKind classifies a plan-lifecycle event.
type PlanEventKind string

const (
	PlanEnter  PlanEventKind = "enter"
	PlanExit   PlanEventKind = "exit"
	PlanWrite  PlanEventKind = "write"
	PlanDenied PlanEventKind = "denied"
)

// PlanEvent is a single plan-lifecycle occurrence in the transcript.
type PlanEvent struct {
	Kind      PlanEventKind `json:"kind"`
	Timestamp *time.Time    `json:"timestamp,omitempty"`
	Reason    string        `json:"reason,omitempty"` // denial reason for PlanDenied
}

// Plan is the exit-plan-mode plan associated with a session plus its lifecycle
// events.
type Plan struct {
	Path     string      `json:"path,omitempty"`
	Slug     string      `json:"slug,omitempty"`
	Content  string      `json:"content,omitempty"`
	Explicit bool        `json:"explicit,omitempty"`
	Events   []PlanEvent `json:"events,omitempty"`
}

// Denial is a single tool denial with its user-supplied reason.
type Denial struct {
	ToolUseID string `json:"toolUseId,omitempty"`
	Tool      string `json:"tool,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// ApprovalStats aggregates tool approval requests for a session by state.
//
// Pending is load-bearing: a run suspended on a tool approval is indistinguishable
// from a run nobody ever asked anything unless the unanswered requests are counted.
// Cancelled and Expired are counted for the same reason — a request that lapsed is
// a fact about the run, not an absence.
type ApprovalStats struct {
	Approved  int      `json:"approved"`
	Denied    int      `json:"denied"`
	Pending   int      `json:"pending"`
	Cancelled int      `json:"cancelled,omitempty"`
	Expired   int      `json:"expired,omitempty"`
	Denials   []Denial `json:"denials,omitempty"`
}

// Health is a derived health signal for a session (low context, cost spike,
// zombie/stopped process, idle).
type Health struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// LiveProcess describes the OS process backing a live session, when matched.
type LiveProcess struct {
	PID           int        `json:"pid,omitempty"`
	Status        string     `json:"status,omitempty"`
	Active        bool       `json:"active"`
	CPUPercent    float64    `json:"cpuPercent,omitempty"`
	MemoryPercent float64    `json:"memoryPercent,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	CWD           string     `json:"cwd,omitempty"`
	Command       string     `json:"command,omitempty"`
}

// LiveHook projects captain-hook's per-session state file. It never carries
// the messaging token: Socket only says whether Claude's socket is known.
type LiveHook struct {
	StateFile string `json:"stateFile"`
	// Alive means the recorded PID runs with the recorded start time.
	Alive            bool            `json:"alive"`
	PID              int             `json:"pid,omitempty"`
	ProcessStartedAt *time.Time      `json:"processStartedAt,omitempty"`
	Socket           bool            `json:"socket"`
	WaiterArmed      bool            `json:"waiterArmed"`
	Waiter           *state.Waiter   `json:"waiter,omitempty"`
	Surface          *state.Surface  `json:"surface,omitempty"`
	Turns            *state.Turns    `json:"turns,omitempty"`
	Stats            *state.Stats    `json:"stats,omitempty"`
	Lineage          *state.Lineage  `json:"lineage,omitempty"`
	Launch           json.RawMessage `json:"launch,omitempty"`
	// Metadata is opaque per-owner data written via PUT .../metadata/{owner}.
	Metadata map[string]json.RawMessage `json:"metadata,omitempty"`
	// Inbox counts captain-owned messages by state: queued, delivered, read.
	Inbox     map[state.MessageState]int `json:"inbox,omitempty"`
	UpdatedAt time.Time                  `json:"updatedAt"`
	EndedAt   *time.Time                 `json:"endedAt,omitempty"`
}
