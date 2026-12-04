package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/state"
)

// ErrUnavailable means the request never reached a live session: there is no
// socket, it refused the connection, or nothing could be written to it.
var ErrUnavailable = errors.New("session control socket unavailable")

// Error is a request the session received and refused.
type Error struct {
	Code    Code
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

// Is lets a refused message or interrupt match api.ErrNoActiveTurn.
func (e *Error) Is(target error) bool {
	return target == api.ErrNoActiveTurn && e.Code == CodeNoActiveTurn
}

// Client talks to one session's control socket.
type Client struct {
	Socket string
	// Dial overrides the unix dialer.
	Dial func(ctx context.Context, socket string) (net.Conn, error)
}

// Discover finds the control socket a live host recorded for sessionID.
func Discover(store state.Store, sessionID string) (Client, error) {
	current, err := store.Load(sessionID)
	if err != nil {
		return Client{}, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if !current.Control.Live() {
		return Client{}, fmt.Errorf("%w: session %s has no live control socket", ErrUnavailable, sessionID)
	}
	return Client{Socket: current.Control.Socket}, nil
}

// Message steers text into the session's running turn.
func (c Client) Message(ctx context.Context, text string) error {
	_, err := c.call(ctx, Request{Op: OpMessage, Text: text})
	return err
}

// Interrupt ends the session's running turn.
func (c Client) Interrupt(ctx context.Context) error {
	_, err := c.call(ctx, Request{Op: OpInterrupt})
	return err
}

// Pending lists the approvals and questions the session is waiting on, oldest first.
func (c Client) Pending(ctx context.Context) ([]Pending, error) {
	response, err := c.call(ctx, Request{Op: OpPending})
	return response.Pending, err
}

// Answer resolves the pending request id. A question's answers travel as
// decision.UpdatedInput["answers"], keyed by 1-based question index.
func (c Client) Answer(ctx context.Context, id string, decision api.ApprovalDecision) error {
	_, err := c.call(ctx, Request{Op: OpAnswer, ID: id, Decision: &decision})
	return err
}

func (c Client) call(ctx context.Context, req Request) (Response, error) {
	encoded, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("control: encode %s request: %w", req.Op, err)
	}
	if len(encoded) >= lineLimit {
		return Response{}, fmt.Errorf("control: %s request is %d bytes, over the %d line limit", req.Op, len(encoded), lineLimit)
	}
	dial := c.Dial
	if dial == nil {
		dial = func(ctx context.Context, socket string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}
	}
	conn, err := dial(ctx, c.Socket)
	if err != nil {
		return Response{}, fmt.Errorf("%w: connect to %s: %w", ErrUnavailable, c.Socket, err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if n, err := conn.Write(append(encoded, '\n')); err != nil {
		if n == 0 {
			return Response{}, fmt.Errorf("%w: write to %s: %w", ErrUnavailable, c.Socket, err)
		}
		return Response{}, fmt.Errorf("control: write %s request to %s: %w", req.Op, c.Socket, err)
	}
	line, err := readLine(bufio.NewReader(conn))
	if err != nil {
		return Response{}, fmt.Errorf("control: read %s response from %s: %w", req.Op, c.Socket, err)
	}
	var response Response
	if err := json.Unmarshal(line, &response); err != nil {
		return Response{}, fmt.Errorf("control: decode %s response from %s: %w", req.Op, c.Socket, err)
	}
	if !response.OK {
		return response, &Error{Code: response.Code, Message: response.Error}
	}
	return response, nil
}
