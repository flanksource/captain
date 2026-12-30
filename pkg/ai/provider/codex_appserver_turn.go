package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/claude"
)

type turnState struct {
	ctx                context.Context
	cancelQuestions    context.CancelFunc
	ch                 chan ai.Event
	usage              *ai.Usage
	usagePresent       bool
	context            *api.ContextUsage
	model              string
	streamed           map[string]string
	toolOutput         map[string]string
	toolNames          map[string]string
	toolProgressAt     map[string]time.Time
	pendingToolResults []ai.Event
	toolResultsMu      sync.Mutex
	toolResultsClosed  bool

	outputSchema     json.RawMessage
	lastAgentMessage string
	terminal         chan struct{}
	termOnce         sync.Once
	started          chan struct{}
	startOnce        sync.Once
	idMu             sync.Mutex
	threadID         string
	turnID           string
	sendMu           sync.Mutex
	closed           bool

	// fileChanges holds each fileChange item's latest changes by item id: the
	// approval Codex raises for it names the item but carries no files.
	fileChangesMu sync.Mutex
	fileChanges   map[string]json.RawMessage

	// req is the turn's request, which a turn that carries on with a late
	// answer runs under too.
	req       ai.Request
	questions asyncQuestions
}

// ids returns the thread and turn the turn runs in, once they are known.
func (ts *turnState) ids() (string, string) {
	ts.idMu.Lock()
	defer ts.idMu.Unlock()
	return ts.threadID, ts.turnID
}

func (ts *turnState) signalTerminal() { ts.termOnce.Do(func() { close(ts.terminal) }) }

// toolProgressInterval is the floor between two in-flight reports of the same
// tool call. Codex streams command output by the line; a build emits thousands,
// and each one reaching a renderer would be a redraw nobody can read.
const toolProgressInterval = 500 * time.Millisecond

// rememberToolName records what a tool call is called, so its later progress
// reports can name it. The call always arrives before its output.
func (ts *turnState) rememberToolName(toolCallID, tool string) {
	if toolCallID == "" || tool == "" {
		return
	}
	if ts.toolNames == nil {
		ts.toolNames = map[string]string{}
	}
	ts.toolNames[toolCallID] = tool
}

// toolProgressEvent reports the newest line of a still-running tool call, or
// reports nothing when the last report for that call was too recent. The output
// itself is still accumulated for the final result either way — this is a
// superseded snapshot, so dropping one loses nothing.
func (ts *turnState) toolProgressEvent(toolCallID string) (ai.Event, bool) {
	if ts.toolProgressAt == nil {
		ts.toolProgressAt = map[string]time.Time{}
	}
	if since, ok := ts.toolProgressAt[toolCallID]; ok && time.Since(since) < toolProgressInterval {
		return ai.Event{}, false
	}
	line := lastNonBlankLine(ts.toolOutput[toolCallID])
	if line == "" {
		return ai.Event{}, false
	}
	ts.toolProgressAt[toolCallID] = time.Now()
	return ai.Event{
		Kind:       ai.EventToolProgress,
		Tool:       ts.toolNames[toolCallID],
		Text:       line,
		ToolCallID: toolCallID,
		Model:      ts.model,
	}, true
}

func lastNonBlankLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

// ownsThread reports whether a notification naming threadID belongs to this
// turn. A sub-agent the model spawns runs in a thread of its own on the same
// app-server; its thread/started would otherwise replace the run's session id
// and its turn/completed would end the parent's turn. Its rollout is still
// written, and filed under its own thread, by the monitor. A notification
// naming no thread, or arriving before the run's thread is known, is the run's.
func (ts *turnState) ownsThread(threadID string) bool {
	own, _ := ts.ids()
	return threadID == "" || own == "" || threadID == own
}

func (ts *turnState) setIDs(threadID, turnID string) {
	ts.idMu.Lock()
	ts.threadID = threadID
	ts.turnID = turnID
	ts.idMu.Unlock()
	ts.signalStarted()
}

func (ts *turnState) signalStarted() {
	if ts.started != nil {
		ts.startOnce.Do(func() { close(ts.started) })
	}
}

func (ts *turnState) waitIDs(ctx context.Context) (string, string, error) {
	if ts.started == nil {
		return "", "", fmt.Errorf("codex app-server: turn identifiers unavailable")
	}
	select {
	case <-ts.started:
	case <-ts.terminal:
		return "", "", fmt.Errorf("codex app-server: turn ended before interrupt was ready")
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	ts.idMu.Lock()
	defer ts.idMu.Unlock()
	if ts.threadID == "" {
		return "", "", fmt.Errorf("codex app-server: turn identifiers unavailable")
	}
	return ts.threadID, ts.turnID, nil
}

func (ts *turnState) send(event ai.Event) {
	ts.sendMu.Lock()
	defer ts.sendMu.Unlock()
	if ts.closed {
		return
	}
	select {
	case ts.ch <- event:
	case <-ts.terminal:
	}
}

func (ts *turnState) finish() {
	if ts.cancelQuestions != nil {
		ts.cancelQuestions()
	}
	ts.signalStarted()
	ts.signalTerminal()
	ts.sendMu.Lock()
	defer ts.sendMu.Unlock()
	if ts.closed {
		return
	}
	ts.closed = true
	close(ts.ch)
}

func (ts *turnState) queueToolResult(event ai.Event) {
	ts.toolResultsMu.Lock()
	defer ts.toolResultsMu.Unlock()
	if ts.toolResultsClosed {
		return
	}
	ts.pendingToolResults = append(ts.pendingToolResults, event)
}

func (ts *turnState) receiveCompleteToolOutput(toolCallID, output string) {
	ts.toolResultsMu.Lock()
	defer ts.toolResultsMu.Unlock()
	if ts.toolResultsClosed {
		return
	}
	for i, event := range ts.pendingToolResults {
		if event.ToolCallID != toolCallID {
			continue
		}
		ts.pendingToolResults = append(ts.pendingToolResults[:i], ts.pendingToolResults[i+1:]...)
		event.Text = output
		if raw, ok := event.Raw.(claude.ToolUse); ok {
			raw.Response = output
			event.Raw = raw
		}
		ts.send(event)
		return
	}
}

func (ts *turnState) flushToolResults() {
	ts.toolResultsMu.Lock()
	defer ts.toolResultsMu.Unlock()
	if ts.toolResultsClosed {
		return
	}
	ts.toolResultsClosed = true
	for _, event := range ts.pendingToolResults {
		ts.send(event)
	}
	ts.pendingToolResults = nil
}
