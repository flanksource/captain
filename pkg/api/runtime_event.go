package api

import (
	"encoding/json"
	"time"
)

// Response is the result of a buffered (non-streaming) provider execution.
type Response struct {
	Text            string
	StructuredData  any
	TerminalOutcome *TerminalOutcome
	ToolApproval    *ToolApprovalState
	Model           string
	Runtime         Runtime
	Usage           Usage
	Context         *ContextUsage
	// CostUSD is the response's reported cost: the provider's authoritative value
	// when it supplies one (the claude CLI's total_cost_usd, the agent's cost_usd),
	// otherwise the provider's list-price estimate. 0 means no cost was reported
	// (the buffered path used to drop it — see finding D4). Consumers should
	// prefer this over recomputing from tokens.
	CostUSD  float64
	Duration time.Duration
	CacheHit bool
	Raw      any

	// Workspace is the run's working-dir runtime state (cwd, git details, changed
	// files, commits, plan). Populated by the agent runner + worktree hook.
	Workspace *Workspace
}

// EventKind classifies a streaming provider Event.
type EventKind string

const (
	EventText        EventKind = "text"
	EventThinking    EventKind = "thinking"
	EventToolUse     EventKind = "tool_use"
	EventToolResult  EventKind = "tool_result"
	EventResult      EventKind = "result"
	EventError       EventKind = "error"
	EventInterrupted EventKind = "interrupted"
	EventSystem      EventKind = "system"
	// EventPermission surfaces a tool-permission request brokered via OnApproval
	// so callers can observe what is awaiting approval. Tool/Input/ToolCallID carry
	// the requested tool; the decision itself flows back through the OnApproval
	// callback, not through the event stream.
	EventPermission EventKind = "permission"

	// EventVerified and EventVerifyFailed carry one verify hook's verdict on the
	// turn that just finished — the loop's definition of done, reported as it is
	// reached. Tool names the check, Text is the report, Duration is its wall
	// clock, and on a failure Text carries the output the next turn will be given.
	//
	// They are distinct kinds rather than an EventSystem line because the verdict
	// is the run's outcome, not a narration of it: a renderer has to colour a pass
	// and a failure differently, a dashboard filters on them, and a transcript
	// reader must be able to find them without matching on prose.
	EventVerified     EventKind = "verified"
	EventVerifyFailed EventKind = "verify_failed"

	// EventVerifyProgress is one in-flight snapshot of a check that has not
	// reached a verdict yet: a fixture run's tests as they land, rate-limited so
	// a chatty runner does not flood the stream. Tool names the check and Raw
	// carries the same *VerifyReport the verdict will, so a renderer redraws the
	// tree from one shape whether the check is running or done.
	EventVerifyProgress EventKind = "verify_progress"

	// EventToolProgress is one in-flight line of output from a tool call that has
	// not returned yet — a long build or test run inside a turn, which otherwise
	// shows nothing between the call and its result. Tool names the tool,
	// ToolCallID correlates it with the call, and Text is the most recent line.
	//
	// Like EventVerifyProgress it is a superseded snapshot, not transcript: a
	// consumer redraws it in place and never commits it, and a runtime with no
	// incremental tool output simply never sends one.
	EventToolProgress EventKind = "tool_progress"

	// EventTurnStart is emitted by the loop before each iteration's
	// ExecuteStream, never by a provider. Raw carries a *TurnStart naming the
	// turn and the request it is about to send, Model the runtime's resolved
	// model and SessionID the session being resumed (empty for a new one). It is
	// loop metadata, so it is not recorded on LoopIteration.Events.
	EventTurnStart EventKind = "turn_start"

	// EventTurn is one complete conversation message an API provider exchanged
	// with the model: the input a request added (system, user or tool results) or
	// the model's whole reply, with Usage set on a reply to that request's tokens.
	// Message carries it. A runtime that writes no transcript of its own emits
	// these so the run can be recorded as one; a reply is emitted before its
	// output is validated, so a run that fails still accounts for it.
	EventTurn EventKind = "turn"
)

// TurnStart is the Raw payload of an EventTurnStart.
type TurnStart struct {
	Iteration     int
	MaxIterations int
	Request       Spec
}

// Event is one item in a streaming provider's output channel.
type Event struct {
	Kind EventKind
	Text string // text content; tool output when Kind == EventToolResult
	// Rejected marks a complete response shown for diagnosis, not an accepted answer.
	Rejected bool

	Tool  string         // when Kind == EventToolUse
	Input map[string]any // when Kind == EventToolUse

	// ToolCallID correlates a tool call with its result. Set on EventToolUse
	// (the call) and EventToolResult (its complete output). Backends that stream
	// output incrementally accumulate it and emit a single EventToolResult.
	ToolCallID string
	// ParentToolCallID is set on a subagent's EventToolUse / EventToolResult: the
	// call ID of the parent's Agent tool call that spawned the subagent. A
	// background subagent can outlive the parent turn, so its calls do not count
	// toward the turn's own completeness.
	ParentToolCallID string
	// ApprovalID is the durable captain_turn_requests UUID associated with an
	// EventPermission. It is distinct from the provider's tool-call ID.
	ApprovalID string
	// Request is the full approval request behind an EventPermission. Tool,
	// Input and ToolCallID stay set alongside it for hosts that read only those.
	Request *ApprovalRequest

	// Message is the conversation message when Kind == EventTurn.
	Message *Message

	Usage     *Usage        // when Kind == EventResult, EventError or an EventTurn reply
	Context   *ContextUsage // provider context snapshot, independent of Usage
	CostUSD   float64       // when Kind == EventResult
	Success   bool          // when Kind == EventResult; for EventToolResult, false = the tool errored
	SessionID string        // when Kind == EventSystem
	Model     string
	// Runtime is the runtime that served the event: a fallback can move a run
	// from one runtime to another, and each keeps its own transcript. Zero when
	// nothing stamped it.
	Runtime Runtime
	Error     string // when Kind == EventError
	Reason    string // when Kind == EventInterrupted or EventVerifyFailed

	// Duration is how long the reported work took, when the event reports a
	// completed unit of work rather than a fragment of one (EventVerified /
	// EventVerifyFailed). Zero elsewhere.
	Duration time.Duration

	// StructuredData is the validated structured output (raw JSON) carried on an
	// EventResult when the request supplied a schema; nil for text-mode runs. It
	// is raw JSON because the streaming contract does not know the caller's Go
	// type — the buffered Execute path unmarshals it into Request.Prompt.Schema.
	StructuredData json.RawMessage
	ToolApproval   *ToolApprovalState

	// Raw carries the backend-native event (e.g. claude.HistoryEntry for the
	// claude_cli stream) so renderers can use the rich pretty-printers in
	// pkg/claude/tools instead of reformatting from Tool/Input.
	Raw any
}
