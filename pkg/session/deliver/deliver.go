// Package deliver sends a message into an agent session that is already running
// and that captain did not launch, through the channel that agent listens on.
// It never types into the agent's prompt and never resumes the session in a
// second process.
//
// A session running captain-hook has a state file (pkg/session/state) naming
// its messaging socket and an inbox its hooks drain. Delivery queues the
// message in that inbox first, so every message has an id, then tries, in
// order: Claude Code's messaging socket, captain's armed waiter, the Codex
// message queue, cmux's agent inbox, and finally leaves it queued for the next
// prompt. Every channel tried and why it was passed over is in the Result.
package deliver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/flanksource/captain/pkg/ai/provider/cmux"
	"github.com/flanksource/captain/pkg/session/amp"
	"github.com/flanksource/captain/pkg/session/process"
	"github.com/flanksource/captain/pkg/session/state"
)

type Channel = state.Channel

const (
	ChannelClaudeSocket Channel = "claude-socket"
	ChannelCodexQueue   Channel = "codex-queue"
	ChannelCmuxMessage  Channel = "cmux-message"
	ChannelAmpThread    Channel = "amp-thread"
)

// ErrNoChannel means no channel reached the session and nothing was sent.
var ErrNoChannel = errors.New("no live delivery channel")

// Status is how far delivery is known to have got: sent into the agent's input
// (the socket acknowledges no more), delivered by one of the session's own
// hooks, or queued for the agent to read at its next step.
type Status string

const (
	StatusSent      Status = "sent"
	StatusDelivered Status = "delivered"
	StatusQueued    Status = "queued"
)

const (
	EnvCodexHome   = hook.EnvCodexHome
	envCodexThread = "CODEX_THREAD_ID"
)

// MessagingKeys are the environment variables read off a live agent process
// that has no state file: the session identity keys that prove the process
// still runs the target session, and codex's home.
var MessagingKeys = []string{"CLAUDE_CODE_SESSION_ID", envCodexThread, EnvCodexHome}

// Target is the live agent a message goes to.
type Target struct {
	// Source is the agent: claude, codex, or amp.
	Source string
	// SessionID is the provider's session id (claude session, codex thread).
	SessionID string
	// Environment is the live process's MessagingKeys.
	Environment map[string]string
	Surface     *process.Surface
}

// Attempt is a channel delivery tried and passed over.
type Attempt struct {
	Channel Channel `json:"channel"`
	Error   string  `json:"error"`
}

type Result struct {
	Channel Channel `json:"channel"`
	Status  Status  `json:"status"`
	// MessageID is the inbox id, set when the session has a state file.
	MessageID string    `json:"messageId,omitempty"`
	Attempts  []Attempt `json:"attempts,omitempty"`
}

// CodexRunner runs the codex CLI using the target process's CODEX_HOME when set.
type CodexRunner func(ctx context.Context, codexHome string, args ...string) error

// Deliverer holds the clients each channel uses; a zero field uses the default.
type Deliverer struct {
	Cmux  *cmux.Client
	Codex CodexRunner
	// Amp defaults to a client with the token from amp.ResolveToken.
	Amp  *amp.Client
	Dial func(ctx context.Context, socket string) (net.Conn, error)
}

// ChooseChannel picks Claude's messaging socket, the Codex queue, or the cmux
// inbox. Codex can run in a cmux pane with its inbox hooks disabled, and cmux
// exposes no per-session drain readiness check.
func ChooseChannel(target Target) (Channel, error) {
	env := target.Environment
	switch {
	case target.Source == "amp":
		if target.SessionID == "" {
			return "", fmt.Errorf("%w: amp session has no thread id", ErrNoChannel)
		}
		return ChannelAmpThread, nil
	case target.Source == "claude" && env[EnvMessagingSocket] != "" && env[EnvMessagingToken] != "":
		return ChannelClaudeSocket, nil
	case target.Source == "codex":
		if target.SessionID == "" {
			return "", fmt.Errorf("%w: codex session has no session id", ErrNoChannel)
		}
		return ChannelCodexQueue, nil
	case target.Surface != nil && target.Surface.SurfaceID != "":
		return ChannelCmuxMessage, nil
	case target.Source == "claude" && env[EnvMessagingSocket] != "":
		return "", fmt.Errorf("%w: claude session %s has %s but no %s", ErrNoChannel, target.SessionID, EnvMessagingSocket, EnvMessagingToken)
	case target.Source == "claude":
		return "", fmt.Errorf("%w: claude session %s has no child process carrying its %s and is not in a cmux pane", ErrNoChannel, target.SessionID, EnvMessagingSocket)
	default:
		return "", fmt.Errorf("%w: session %s (%s) is not claude, codex, or in a cmux pane", ErrNoChannel, target.SessionID, target.Source)
	}
	dir, err := state.DefaultDir()
	if err != nil {
		return state.Store{}, err
	}
	return state.Store{Dir: dir}, nil
}

// delivery is one message on its way through the channels.
type delivery struct {
	Deliverer
	store   state.Store
	target  Target
	session *state.State // nil when the session has no live state file
	message state.Message
	result  Result
}

func (d Deliverer) Deliver(ctx context.Context, target Target, text string) (Result, error) {
	store, err := d.StateStore()
	if err != nil {
		return Result{}, err
	}
	switch channel {
	case ChannelClaudeSocket:
		err = d.sendClaudeSocket(ctx, target.Environment[EnvMessagingSocket], target.Environment[EnvMessagingToken], text)
		if errors.Is(err, errSocketUnavailable) && ctx.Err() == nil {
			return d.deliverToCmux(ctx, target, text, err)
		}
		return Result{Channel: channel, Status: StatusSent}, err
	case ChannelCmuxMessage:
		err = d.messageCmux(ctx, target, text)
		return Result{Channel: channel, Status: StatusQueued}, err
	case ChannelAmpThread:
		err = d.sendAmpThread(ctx, target.SessionID, text)
		return Result{Channel: channel, Status: StatusQueued}, err
	default:
		err = d.queueCodex(ctx, target, text)
		if errors.Is(err, errCodexQueueUnavailable) && ctx.Err() == nil {
			return d.deliverToCmux(ctx, target, text, err)
		}
		return Result{Channel: channel, Status: StatusQueued}, err
	}
	if run.session != nil {
		if run.message, err = store.Enqueue(target.SessionID, state.Message{From: messageSender, Text: text}); err != nil {
			return Result{}, err
		}
		run.result.MessageID = run.message.ID
	}
	for _, step := range []func(context.Context, string) (bool, error){
		run.viaClaudeSocket, run.viaWaiter, run.viaCodexQueue, run.viaCmux, run.viaInbox,
	} {
		done, err := step(ctx, text)
		if err != nil || done {
			return run.result, err
		}
	}
	return Result{Attempts: run.result.Attempts}, run.noChannel()
}

func (r *delivery) loadSession() error {
	session, err := r.store.Load(r.target.SessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if session.Process != nil && session.EndedAt == nil && state.Live(*session.Process) {
		r.session = &session
	}
	return nil
}

func (r *delivery) noChannel() error {
	if len(r.result.Attempts) == 0 {
		return fmt.Errorf("%w: session %s (%s) has no captain-hook state, socket, codex thread or cmux pane", ErrNoChannel, r.target.SessionID, r.target.Source)
	}
	var errs []error
	for _, attempt := range r.result.Attempts {
		errs = append(errs, fmt.Errorf("%s: %s", attempt.Channel, attempt.Error))
	}
	return fmt.Errorf("%w: %w", ErrNoChannel, errors.Join(errs...))
}

// send claims the queued message for channel and runs push. A push refused
// before any byte left (unavailable) returns the message to the queue and lets
// the next channel try; any other failure is final, since the agent may
// already have it. A message a hook claimed first is already delivered.
func (r *delivery) send(channel Channel, status Status, push func() error, unavailable error) (bool, error) {
	if r.session != nil {
		claimed, won, err := r.store.Claim(r.target.SessionID, r.message.ID, channel)
		if err != nil {
			return false, err
		}
		if !won {
			return r.claimedElsewhere()
		}
		r.message = claimed
	}
	err := push()
	if err == nil {
		r.result.Channel, r.result.Status = channel, status
		return true, nil
	}
	if !errors.Is(err, unavailable) {
		return false, err
	}
	r.result.Attempts = append(r.result.Attempts, Attempt{Channel: channel, Error: err.Error()})
	if r.session != nil {
		if releaseErr := r.store.Release(r.target.SessionID, r.message.ID); releaseErr != nil {
			return false, errors.Join(err, releaseErr)
		}
	}
	return false, nil
}

// claimedElsewhere reports a message one of the session's hooks took between
// queueing and the push: it reached the agent through that hook.
func (r *delivery) claimedElsewhere() (bool, error) {
	messages, err := r.store.Messages(r.target.SessionID)
	if err != nil {
		return false, err
	}
	for _, m := range messages {
		if m.ID == r.message.ID && m.Delivery != nil {
			r.result.Channel, r.result.Status = m.Delivery.Channel, StatusDelivered
			return true, nil
		}
	}
	return false, fmt.Errorf("message %s left session %s's queue without a delivery record", r.message.ID, r.target.SessionID)
}

func (r *delivery) viaClaudeSocket(ctx context.Context, _ string) (bool, error) {
	if r.target.Source != "claude" || r.session == nil {
		return false, nil
	}
	if r.session.Messaging == nil {
		r.skip(ChannelClaudeSocket, "the session's hooks report no CLAUDE_CODE_MESSAGING_SOCKET")
		return false, nil
	}
	return r.send(ChannelClaudeSocket, StatusSent, func() error {
		return r.sendClaudeSocket(ctx, r.session.Messaging.Socket, r.session.Messaging.Token, r.payload(""))
	}, errSocketUnavailable)
}

func (r *delivery) viaWaiter(context.Context, string) (bool, error) {
	if r.session == nil || r.target.Source != "claude" {
		return false, nil
	}
	if !r.session.Waiter.Armed(time.Now()) {
		r.skip(ChannelWaiter, "no captain-hook waiter is armed")
		return false, nil
	}
	r.result.Channel, r.result.Status = ChannelWaiter, StatusQueued
	return true, nil
}

func (r *delivery) viaCodexQueue(ctx context.Context, text string) (bool, error) {
	if r.target.Source != "codex" {
		return false, nil
	}
	if r.target.SessionID == "" {
		r.skip(ChannelCodexQueue, "codex session has no session id")
		return false, nil
	}
	return r.send(ChannelCodexQueue, StatusQueued, func() error {
		return r.queueCodex(ctx, r.codexTarget(), r.payload(text))
	}, errCodexQueueUnavailable)
}

func (r *delivery) codexTarget() Target {
	target := r.target
	if r.session != nil && r.session.Codex != nil && r.session.Codex.Home != "" {
		target.Environment = map[string]string{EnvCodexHome: r.session.Codex.Home}
	}
	return target
}

func (r *delivery) viaCmux(ctx context.Context, text string) (bool, error) {
	surface := r.target.Surface
	if r.session != nil && r.session.Surface != nil && r.session.Surface.SurfaceID != "" {
		surface = r.session.Surface
	}
	if surface == nil || surface.SurfaceID == "" {
		return false, nil
	}
	// cmux's own failure is final: "Socket closed before reply" cannot tell
	// whether the message was queued.
	return r.send(ChannelCmuxMessage, StatusQueued, func() error {
		return r.messageCmux(ctx, surface.SurfaceID, r.payload(text))
	}, errNeverUnavailable)
}

// viaInbox leaves the message queued: the session's next prompt or SessionStart
// hook pulls it as additional context.
func (r *delivery) viaInbox(context.Context, string) (bool, error) {
	if r.session == nil {
		return false, nil
	}
	r.result.Channel, r.result.Status = ChannelInbox, StatusQueued
	return true, nil
}

// payload is the text a channel carries: framed with the inbox id when the
// session has a state file, so transcript ingest can record the agent read it.
func (r *delivery) payload(text string) string {
	if r.session == nil {
		return text
	}
	return hook.FormatMessages([]state.Message{r.message})
}

func (r *delivery) skip(channel Channel, reason string) {
	r.result.Attempts = append(r.result.Attempts, Attempt{Channel: channel, Error: reason})
}

// errNeverUnavailable marks a channel whose every failure is final.
var errNeverUnavailable = errors.New("channel has no retryable failure")
