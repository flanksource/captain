// Package hook is captain's side of the agent hook protocol: the payloads
// Claude Code and codex hand their hooks, the event captain serve ingests, the
// session state a hook records, and the catalog of hooks captain installs.
//
// cmd/captain-hook runs this on every hook invocation, so like
// pkg/session/state it is a leaf: standard library and pkg/session/state only.
package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	// ServeURLEnv names the variable captain serve exports with its listen
	// address, so hooks find the right instance even off the default port.
	ServeURLEnv = "CAPTAIN_SERVER_URL"
	// DefaultServeURL is captain serve's default listen address.
	DefaultServeURL = "http://localhost:9020"

	// CodexEventTurnComplete is the only event codex's notify mechanism emits.
	CodexEventTurnComplete = "agent-turn-complete"
	// ClaudeEventStatusLine carries Claude Code's client-estimated session total.
	ClaudeEventStatusLine = "StatusLine"
)

// ServeURL resolves the running captain serve: $CAPTAIN_SERVER_URL when set,
// else the default port on localhost.
func ServeURL() string {
	if url := strings.TrimSpace(os.Getenv(ServeURLEnv)); url != "" {
		return url
	}
	return DefaultServeURL
}

// Event is one normalized real-time signal: a Claude Code lifecycle or
// status-line event, or codex's notify agent-turn-complete. Events carry exact
// session identity and transcript location, and the agent PID the hook ran
// under, replacing ps-based discovery for sessions that have hooks installed.
type Event struct {
	Provider         string    `json:"provider,omitempty"` // claude | codex
	Event            string    `json:"event"`
	SessionID        string    `json:"sessionId,omitempty"` // provider session id / codex thread id
	TranscriptPath   string    `json:"transcriptPath,omitempty"`
	CWD              string    `json:"cwd,omitempty"`
	Detail           string    `json:"detail,omitempty"` // SessionStart source / SessionEnd reason
	PID              int       `json:"pid,omitempty"`
	ClaudeCLICostUSD *float64  `json:"claudeCliCostUsd,omitempty"`
	ReceivedAt       time.Time `json:"-"`
}

type claudePayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
	Source         string `json:"source"`
	Reason         string `json:"reason"`
}

// ParseClaude maps a Claude Code hook's stdin JSON onto an Event.
func ParseClaude(data []byte) (Event, error) {
	var input claudePayload
	if err := json.Unmarshal(data, &input); err != nil {
		return Event{}, fmt.Errorf("parse claude hook payload: %w", err)
	}
	if input.HookEventName == "" {
		return Event{}, fmt.Errorf("claude hook payload has no hook_event_name")
	}
	detail := input.Source
	if detail == "" {
		detail = input.Reason
	}
	return Event{
		Provider: "claude", Event: input.HookEventName, SessionID: input.SessionID,
		TranscriptPath: input.TranscriptPath, CWD: input.CWD, Detail: detail,
	}, nil
}

type claudeStatusLinePayload struct {
	SessionID      string `json:"session_id"`
	TranscriptPath string `json:"transcript_path"`
	CWD            string `json:"cwd"`
	Cost           struct {
		TotalCostUSD *float64 `json:"total_cost_usd"`
	} `json:"cost"`
}

// ParseClaudeStatusLine maps Claude Code's status-line stdin onto a
// session-level CLI estimate. The status line is the only interactive artifact
// that carries Claude Code's cumulative USD estimate.
func ParseClaudeStatusLine(data []byte) (Event, error) {
	var payload claudeStatusLinePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return Event{}, fmt.Errorf("parse claude status-line payload: %w", err)
	}
	if strings.TrimSpace(payload.SessionID) == "" {
		return Event{}, fmt.Errorf("claude status-line payload has no session_id")
	}
	if strings.TrimSpace(payload.TranscriptPath) == "" {
		return Event{}, fmt.Errorf("claude status-line payload has no transcript_path")
	}
	if payload.Cost.TotalCostUSD == nil || *payload.Cost.TotalCostUSD < 0 {
		return Event{}, fmt.Errorf("claude status-line payload has no nonnegative cost.total_cost_usd")
	}
	return Event{
		Provider: "claude", Event: ClaudeEventStatusLine, SessionID: strings.TrimSpace(payload.SessionID),
		TranscriptPath: payload.TranscriptPath, CWD: payload.CWD,
		ClaudeCLICostUSD: payload.Cost.TotalCostUSD,
	}, nil
}

// codexNotifyPayload is the JSON codex appends as the final notify argv
// argument (codex-rs legacy_notify): kebab-case keys, one event type.
type codexNotifyPayload struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread-id"`
	TurnID   string `json:"turn-id"`
	CWD      string `json:"cwd"`
}

// ParseCodexNotify maps a codex notify invocation onto an Event. The rollout
// path is not in the payload; the monitor resolves it from the thread id.
func ParseCodexNotify(args []string) (Event, error) {
	if len(args) == 0 {
		return Event{}, fmt.Errorf("codex notify payload argument is missing")
	}
	var payload codexNotifyPayload
	if err := json.Unmarshal([]byte(args[len(args)-1]), &payload); err != nil {
		return Event{}, fmt.Errorf("parse codex notify payload: %w", err)
	}
	if payload.Type == "" {
		return Event{}, fmt.Errorf("codex notify payload has no type")
	}
	return Event{
		Provider: "codex", Event: payload.Type, SessionID: payload.ThreadID,
		CWD: payload.CWD, Detail: payload.TurnID,
	}, nil
}

// Post delivers one event to a captain serve instance. Callers own the deadline.
func Post(ctx context.Context, baseURL string, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("encode hook event: %w", err)
	}
	url := strings.TrimRight(baseURL, "/") + "/api/captain/hooks/" + ev.Provider
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build hook event request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("deliver hook event: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("deliver hook event: %s returned %s", url, resp.Status)
	}
	return nil
}
