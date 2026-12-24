// Package control is the socket captain's own provider host serves for an
// agent session it runs (the claude agent, the codex app-server), so another
// process can reach the live session natively: send a message into the
// running turn, interrupt it, list the approvals and questions the agent is
// waiting on, and answer one.
//
// The provider binds the socket once it learns its session id and records the
// path in that session's state file (state.State.Control); Discover reads it
// back. The socket is created 0600 in the 0700 state directory, so only the
// user's own processes reach it.
//
// The wire is one JSON Request line and one JSON Response line per connection.
package control

import (
	"time"

	"github.com/flanksource/captain/pkg/api"
)

// Op is what a Request asks the session to do.
type Op string

const (
	// OpMessage steers Text into the running turn.
	OpMessage Op = "message"
	// OpInterrupt ends the running turn.
	OpInterrupt Op = "interrupt"
	// OpPending lists the approvals and questions the agent is waiting on.
	OpPending Op = "pending"
	// OpAnswer answers the pending request ID with Decision.
	OpAnswer Op = "answer"
)

type Request struct {
	Op       Op                    `json:"op"`
	Text     string                `json:"text,omitempty"`
	ID       string                `json:"id,omitempty"`
	Decision *api.ApprovalDecision `json:"decision,omitempty"`
}

// Code classifies a refused Request.
type Code string

const (
	// CodeNoActiveTurn: the session is between turns; nothing was sent.
	CodeNoActiveTurn Code = "no_active_turn"
	// CodeNotPending: no pending request has that ID (never did, or already answered).
	CodeNotPending Code = "not_pending"
	// CodeInvalid: the request is malformed or the decision does not fit the request.
	CodeInvalid Code = "invalid"
	// CodeFailed: the agent refused or failed the operation.
	CodeFailed Code = "failed"
)

type Response struct {
	OK      bool      `json:"ok"`
	Code    Code      `json:"code,omitempty"`
	Error   string    `json:"error,omitempty"`
	Pending []Pending `json:"pending,omitempty"`
}

// Pending is an approval or question the agent is blocked on.
type Pending struct {
	ID        string              `json:"id"`
	Request   api.ApprovalRequest `json:"request"`
	CreatedAt time.Time           `json:"createdAt"`
}

// lineLimit bounds one Request or Response line.
const lineLimit = 1 << 20
