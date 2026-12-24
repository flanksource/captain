package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session/deliver"
)

// ErrDeliveryUnconfirmed marks a delivery that failed after the session may
// have taken the message: sending it again could have it acted on twice. Any
// other delivery error sent nothing.
var ErrDeliveryUnconfirmed = errors.New("the session may have received the message")

// SessionDelivery is a message for a session whether or not it still runs.
type SessionDelivery struct {
	SessionID string
	// Text is sent into the session while it is live.
	Text string
	// Resume is launched, resuming SessionID, once it is not. Its
	// Options.ResumeFallback names the model of the session that replaces one
	// that cannot be resumed. Nil refuses a session that is not live.
	Resume *PromptInvocation
}

// SessionDelivered is where a SessionDelivery went: Sent into the live session,
// or the Run that resumes it.
type SessionDelivered struct {
	Sent *deliver.Result
	Run  *PromptRunResult
}

var launchPromptFunc = LaunchPrompt

// DeliverOrResume sends a message into a live session, or resumes the session
// with it. A live session that cannot take the message is an error rather than
// resumed: a second process would write to the same transcript.
func DeliverOrResume(ctx context.Context, request SessionDelivery) (SessionDelivered, error) {
	sent, err := deliverSession(ctx, request.SessionID, request.Text)
	if err == nil {
		return SessionDelivered{Sent: &sent}, nil
	}
	if request.Resume == nil || (!errors.Is(err, errSessionNotLive) && !isUnknownSession(err)) {
		return SessionDelivered{}, err
	}
	invocation := *request.Resume
	invocation.Options.Resume = request.SessionID
	run, err := launchPromptFunc(ctx, invocation)
	if err != nil {
		return SessionDelivered{}, fmt.Errorf("resuming session %s: %w", request.SessionID, err)
	}
	return SessionDelivered{Run: &run}, nil
}

// deliverSession sends text into the live session id names, recorded or not.
func deliverSession(ctx context.Context, id, text string) (deliver.Result, error) {
	item, err := resolveSessionItem(ctx, id)
	if isUnknownSession(err) {
		item, err = unrecordedLiveSession(id, err)
	}
	if err != nil {
		return deliver.Result{}, err
	}
	return deliverLiveSession(ctx, item, liveMessage{Text: text})
}

func isUnknownSession(err error) bool {
	var refusal chatHTTPError
	return errors.Is(err, database.ErrSessionNotFound) || (errors.As(err, &refusal) && refusal.status == http.StatusNotFound)
}

// unrecordedLiveSession is session id as its own process declares it, for one
// running before its transcript is ingested; unknown when no process does.
func unrecordedLiveSession(id string, unknown error) (SessionGetItem, error) {
	processes, err := discoverSessionProcesses()
	if err != nil {
		return SessionGetItem{}, err
	}
	for _, source := range []string{"claude", "codex"} {
		if process := originalSessionProcess(processes, source, id); process != nil {
			return SessionGetItem{CaptainID: id, ProviderSessionID: id, Summary: SessionRecord{ID: id, Source: source, CWD: process.CWD}}, nil
		}
	}
	return SessionGetItem{}, unknown
}
