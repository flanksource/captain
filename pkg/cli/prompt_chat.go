package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/task"
	"github.com/google/uuid"
)

const chatIdleTimeout = 10 * time.Minute

type chatSession struct {
	delivery    sync.Mutex
	turnContext context.Context
	mu          sync.Mutex
	runID       string
	rendered    PromptRenderResult
	timeout     time.Duration
	stream      *runStream
	wake        chan struct{}

	provider   ai.Provider
	streamer   ai.StreamingProvider
	baseCancel context.CancelFunc
	task       *task.Task
	turnCancel context.CancelFunc
	turnDone   chan struct{}
	acc        *promptEventAccumulator

	state           ChatStateFrame
	queue           []ChatQueuedMessage
	discarded       []string
	interruptedTurn int
	recordedTurns   int
	// spent and used are the cost and tokens of the chat's turns so far. A
	// workflow chat's budget bounds spent.
	spent float64
	used  ai.Usage
	// sessionIDs are the sessions the chat's recorded runs were filed on, and
	// lastOutcome the state its last recorded run ended in: what the chat's
	// end writes as their terminal lifecycle (see endSessions).
	sessionIDs  []uuid.UUID
	lastOutcome database.PromptRunState
	terminal    bool
	// finishing is set by finish and read by the idle chat it wakes.
	finishing bool
	startedAt time.Time
	binding   *promptSessionBinding
	// admissionSessionID is the captain session a fresh chat files every turn
	// on; nil for a batch member or a chat that continues a provider session.
	admissionSessionID uuid.UUID
	// permissionMode is the posture explicitly requested for the run — the
	// rendered one until a switch replaces it — and what follow-up turns carry.
	permissionMode api.PermissionMode
	// model is the one the person switched to, which follow-up turns carry.
	model *api.Model
}

func newChatSession(runID string, rendered PromptRenderResult, timeout time.Duration, stream *runStream, binding *promptSessionBinding) *chatSession {
	chat := &chatSession{
		runID: runID, rendered: rendered, timeout: timeout, stream: stream, binding: binding,
		wake: make(chan struct{}, 1), startedAt: time.Now(),
		permissionMode: rendered.Input.Permissions.Mode,
		state: ChatStateFrame{
			RunID: runID, Status: "starting", Capabilities: renderedCapabilities(rendered),
			SessionID: strings.TrimSpace(rendered.Input.SessionID), Model: rendered.Model,
		},
	}
	if binding == nil && strings.TrimSpace(rendered.Input.SessionID) == "" {
		chat.admissionSessionID = uuid.New()
	}
	p, _ := api.ProviderByName(rendered.Provider)
	chat.setPermissionModesLocked(api.RuntimeOf(p, api.RuntimeMode(rendered.Mode)))
	stream.setChatState(chat.state)
	return chat
}

// setPermissionModesLocked projects the runtime's honoured postures and the
// current one onto the state frame. An unstated posture reads as default only
// where the runtime honours default at all.
func (c *chatSession) setPermissionModesLocked(runtime api.Runtime) {
	c.state.PermissionModes = api.SupportedPermissionModes(providerOf(runtime), runtime.Mode)
	c.state.PermissionMode = c.permissionMode
	if c.permissionMode == "" && slices.Contains(c.state.PermissionModes, api.PermissionDefault) {
		c.state.PermissionMode = api.PermissionDefault
	}
}

func (c *chatSession) run(t *task.Task) (PromptRunSummary, error) {
	// A chat idles between turns for up to chatIdleTimeout, so a host draining
	// its own tasks (task.Wait) must not wait on it.
	t.SetBackground(true)
	baseCtx, cancel := context.WithCancel(t.Context())
	c.mu.Lock()
	if c.terminal {
		c.mu.Unlock()
		cancel()
		return PromptRunSummary{RunID: c.runID, Error: "stopped"}, errors.New("stopped")
	}
	c.baseCancel = cancel
	c.mu.Unlock()
	c.stream.setCancel(cancel)
	defer cancel()
	if err := baseCtx.Err(); err != nil {
		return c.fail(t, err)
	}

	req, cfg := c.rendered.Input, c.rendered.Config
	c.stream.attachPage(c.rendered, &cfg)
	if err := preparePromptAttachments(baseCtx, &req, cfg); err != nil {
		return c.fail(t, err)
	}
	tools, err := promptrun.BindInlineTools(&req, &cfg)
	if err != nil {
		return c.fail(t, err)
	}
	checkout := checkoutOf(req)
	c.stream.trackSandbox(cfg)
	provider, prepared, cleanup, err := buildProvider(baseCtx, &req, cfg)
	if err != nil {
		return c.fail(t, err)
	}
	defer cleanup()
	defer closeProvider(provider)
	if !promptrun.Relocates(cfg) {
		run := preparedRun{Cwd: req.Cwd(), Checkout: checkout}
		if prepared != nil {
			run.Workspace = prepared.Workspace
		}
		c.stream.trackWorkspace(baseCtx, run)
	}
	// One tools environment serves every turn: prepared where setup left the
	// chat, and torn down before setup's own cleanup when the chat ends.
	if tools != nil {
		defer func() {
			if err := tools.Close(); err != nil {
				log.Errorf("close chat inline tools: %v", err)
			}
		}()
		tools.SetRun(req.Cwd(), req.Setup)
		if err := tools.Prepare(baseCtx); err != nil {
			return c.fail(t, err)
		}
	}
	streamer, ok := provider.(ai.StreamingProvider)
	if !ok {
		return c.fail(t, fmt.Errorf("runtime %s/%s does not support streaming", c.rendered.Provider, c.rendered.Mode))
	}
	c.attach(provider, streamer, t)
	c.acc.cwd = req.Cwd()
	return c.converse(baseCtx, t, req)
}

// attach gives the chat the live session its turns run on.
func (c *chatSession) attach(provider ai.Provider, streamer ai.StreamingProvider, sink taskSink) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.provider = provider
	c.streamer = streamer
	c.acc = newPromptEventAccumulator(c.stream.publish, sink, c.rendered.Model, c.rendered.Mode)
	c.acc.idPrefix = c.runID
	c.acc.verify = c.stream.setVerify
}

// converse answers req, then each follow-up, until the chat ends.
func (c *chatSession) converse(baseCtx context.Context, t *task.Task, req ai.Request) (PromptRunSummary, error) {
	next := req
	for {
		turn, turnErr := c.runTurn(baseCtx, next)
		if err := c.endTurn(next, turn, turnErr); err != nil {
			return c.fail(t, err)
		}
		nextMessage, waitErr := c.waitForMessage(baseCtx, turn.Summary)
		if errors.Is(waitErr, errChatIdle) {
			if err := c.endSessions(nil); err != nil {
				return c.fail(t, err)
			}
			return c.complete(t, turn.Summary), nil
		}
		if waitErr != nil {
			if c.stream.wasStopped() || errors.Is(waitErr, context.Canceled) {
				return c.fail(t, errors.New("stopped"))
			}
			return c.fail(t, waitErr)
		}
		next = c.followUpRequest(req, nextMessage.Text)
		if workflowConfigured(req.Workflow) {
			// A follow-up can change files too: the workflow judges and commits
			// what it leaves, in the directory setup prepared.
			next.Workflow, next.Setup = req.Workflow, req.Setup
		}
	}
}

// errChatIdle ends a chat as successful: it idled out, cannot take a follow-up,
// or was finished.
var errChatIdle = errors.New("chat idle timeout")

// finish ends an idle chat as successful, where stop records it cancelled. A
// message that arrives before the chat ends is answered first.
func (c *chatSession) finish() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.terminal {
		return newChatError(http.StatusConflict, "the run has already ended")
	}
	if c.state.Status != "idle" || len(c.queue) > 0 {
		return newChatError(http.StatusConflict, "the agent is still working; stop it, or wait for its turn to end")
	}
	c.finishing = true
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return nil
}

// chatTurn is how one turn of a chat ended.
type chatTurn struct {
	Summary     PromptRunSummary
	Interrupted bool
	// Delivered is set once the provider answered the turn with any event: its
	// prompt reached the provider, so the turn is part of the session's history.
	Delivered bool
	// Recorded is set when the turn filed its own run, as a workflow's does.
	Recorded bool
}

// endTurn records a turn that reached the provider, however it ended, and
// returns the error that ends the chat, if any.
func (c *chatSession) endTurn(req ai.Request, turn chatTurn, turnErr error) error {
	if c.stream.wasStopped() {
		turnErr = errors.New("stopped")
	}
	if turn.Recorded || !turn.Delivered {
		return turnErr
	}
	if err := c.persistTurn(req, turn, turnErr); err != nil {
		return errors.Join(turnErr, err)
	}
	return turnErr
}

func (c *chatSession) runTurn(baseCtx context.Context, req ai.Request) (chatTurn, error) {
	turnCtx, cancel, err := runContext(baseCtx, req, c.timeout)
	if err != nil {
		return chatTurn{}, err
	}
	turnDone := make(chan struct{})
	c.mu.Lock()
	c.state.Turn++
	c.state.TurnID = fmt.Sprintf("%s:%d", c.runID, c.state.Turn)
	c.turnContext = turnCtx
	turn := c.state.Turn
	c.state.Status = "starting"
	c.turnCancel = cancel
	c.turnDone = turnDone
	state := c.stateCopyLocked()
	streamer := c.streamer
	c.mu.Unlock()
	c.stream.setChatState(state)
	defer func() {
		cancel()
		close(turnDone)
		c.mu.Lock()
		c.turnCancel = nil
		c.turnDone = nil
		c.mu.Unlock()
	}()

	if workflowConfigured(req.Workflow) {
		return c.workflowTurn(turnCtx, turn, req)
	}
	events, err := streamer.ExecuteStream(turnCtx, req)
	if err != nil {
		return chatTurn{}, err
	}
	var result chatTurn
	var eventErr string
	var turnUsage ai.Usage
	var turnCost float64
	for event := range events {
		if !result.Delivered {
			result.Delivered = true
			c.markRunning(event.SessionID)
		}
		if event.SessionID != "" {
			c.rememberSession(event.SessionID)
		}
		if event.Kind == ai.EventError {
			eventErr = event.Error
		}
		if event.Usage != nil && event.Kind == ai.EventResult {
			turnUsage = turnUsage.Add(*event.Usage)
		}
		turnCost += event.CostUSD
		c.acc.handle(turn, event)
	}
	sessionID, model, _, _ := c.acc.snapshot()
	usage, cost := c.charge(turnUsage, turnCost)
	if sessionID != "" {
		c.rememberSession(sessionID)
	}
	c.mu.Lock()
	result.Interrupted = c.interruptedTurn == turn
	if result.Interrupted {
		c.interruptedTurn = 0
	}
	c.mu.Unlock()
	result.Summary = PromptRunSummary{
		RunID: c.runID, SessionID: sessionID, Model: model,
		Provider: c.provider.GetRuntime().Provider, Mode: string(c.provider.GetRuntime().Mode), InputTokens: usage.InputTokens,
		OutputTokens: usage.OutputTokens, CostUSD: cost,
		Duration: time.Since(c.startedAt).Round(time.Millisecond).String(), Success: true,
	}
	if eventErr != "" && !result.Interrupted {
		result.Summary.Success, result.Summary.Error = false, eventErr
		return result, errors.New(eventErr)
	}
	return result, nil
}

func (c *chatSession) waitForMessage(ctx context.Context, summary PromptRunSummary) (ChatQueuedMessage, error) {
	timer := time.NewTimer(chatIdleTimeout)
	defer timer.Stop()
	for {
		c.delivery.Lock()
		c.mu.Lock()
		c.delivery.Unlock()
		now := time.Now()
		c.queue = slices.DeleteFunc(c.queue, func(msg ChatQueuedMessage) bool { return msg.Expired(now) })
		c.state.Queued = slices.Clone(c.queue)
		if len(c.queue) > 0 {
			c.finishing = false
			message := c.popQueueLocked()
			state := c.stateCopyLocked()
			c.mu.Unlock()
			c.stream.setChatState(state)
			return message, nil
		}
		if c.finishing || !c.state.Capabilities.FollowUp {
			c.mu.Unlock()
			return ChatQueuedMessage{}, errChatIdle
		}
		c.state.Status = "idle"
		c.state.Summary = &summary
		state := c.stateCopyLocked()
		c.mu.Unlock()
		c.stream.setChatState(state)
		select {
		case <-ctx.Done():
			return ChatQueuedMessage{}, ctx.Err()
		case <-timer.C:
			return ChatQueuedMessage{}, errChatIdle
		case <-c.wake:
		}
	}
}

func (c *chatSession) send(ctx context.Context, request ChatMessageRequest) (ChatMessageResponse, error) {
	c.delivery.Lock()
	defer c.delivery.Unlock()
	if request.Delivery == chat.Cancel || request.Delivery == chat.Steer {
		return c.changeQueued(ctx, request)
	}
	if request.Delivery != "" && request.Delivery != chat.Queue {
		return ChatMessageResponse{}, newChatError(400, "unknown delivery")
	}
	text := strings.TrimSpace(request.Text)
	if text == "" {
		return ChatMessageResponse{}, newChatError(http.StatusBadRequest, "message text is required")
	}
	messageID := strings.TrimSpace(request.MessageID)
	if messageID == "" {
		messageID = uuid.NewString()
	}
	message := ChatQueuedMessage{MessageID: messageID, Text: text, ExpiresAt: request.ExpiresAt}
	if message.Expired(time.Now()) {
		return ChatMessageResponse{}, newChatError(400, "prompt has expired")
	}
	if request.Delivery == chat.Queue {
		until := chat.Deadline(time.Now(), request.ExpiresAt, chat.Queue)
		message.ExpiresAt = &until
	}
	if request.PermissionMode != "" && request.PermissionMode != c.currentPermissionMode() {
		if _, err := c.setPermissionMode(ctx, request.PermissionMode); err != nil {
			return ChatMessageResponse{}, err
		}
	}

	c.mu.Lock()
	if c.terminal {
		c.mu.Unlock()
		return ChatMessageResponse{}, newChatError(http.StatusConflict, "run is terminal")
	}
	status := c.state.Status
	capabilities := c.state.Capabilities
	provider := c.provider
	if status == "interrupting" || status == "stopping" {
		c.mu.Unlock()
		return ChatMessageResponse{}, newChatError(http.StatusConflict, "run is not ready for a message")
	}
	for _, queued := range c.queue {
		if queued.MessageID == messageID {
			c.mu.Unlock()
			if queued.Text != text {
				return ChatMessageResponse{}, newChatError(409, "message id already used")
			}
			return ChatMessageResponse{RunID: c.runID, MessageID: messageID, Status: "queued", Capabilities: capabilities}, nil
		}
	}
	if status == "running" && capabilities.Steer && request.Delivery == "" &&
		(request.ExpectedTurnID == "" || request.ExpectedTurnID == c.state.TurnID) &&
		(c.turnContext == nil || c.turnContext.Err() == nil) {
		c.mu.Unlock()
		req := c.followUpRequest(c.rendered.Input, text)
		err := (chat.Steering{Provider: provider, Input: req, ExpiresAt: chat.Deadline(time.Now(), request.ExpiresAt, chat.Steer)}).Send(ctx)
		if err == nil {
			c.publishUser(message)
			return ChatMessageResponse{RunID: c.runID, MessageID: messageID, Status: "steered", Capabilities: capabilities}, nil
		}
		if !errors.Is(err, api.ErrNoActiveTurn) {
			return ChatMessageResponse{}, err
		}
		c.mu.Lock()
		status = c.state.Status
		if c.terminal || status == "interrupting" || status == "stopping" || message.Expired(time.Now()) {
			c.mu.Unlock()
			return ChatMessageResponse{}, newChatError(http.StatusConflict, "run cannot accept this message")
		}
	}
	if !capabilities.FollowUp {
		c.mu.Unlock()
		return ChatMessageResponse{}, newChatError(http.StatusConflict, "active provider cannot accept follow-up messages")
	}
	c.queue = append(c.queue, message)
	c.state.Queued = append([]ChatQueuedMessage(nil), c.queue...)
	state := c.stateCopyLocked()
	c.mu.Unlock()
	if message.ExpiresAt == nil {
		c.publishUser(message)
	}
	c.stream.setChatState(state)
	if status == "idle" {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	responseStatus := "queued"
	if status == "idle" {
		responseStatus = "started"
	}
	return ChatMessageResponse{RunID: c.runID, MessageID: messageID, Status: responseStatus, Capabilities: capabilities}, nil
}

func (c *chatSession) interrupt(ctx context.Context) (ChatInterruptResponse, error) {
	c.delivery.Lock()
	defer c.delivery.Unlock()
	c.mu.Lock()
	if c.terminal || c.state.Status != "running" || !c.state.Capabilities.Interrupt {
		c.mu.Unlock()
		return ChatInterruptResponse{}, newChatError(http.StatusConflict, "run cannot be interrupted")
	}
	provider := c.provider
	turn := c.state.Turn
	queued := append([]ChatQueuedMessage(nil), c.queue...)
	c.state.Status = "interrupting"
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)

	interruptible, ok := api.ProviderAs[api.InterruptibleProvider](provider)
	if !ok {
		c.restoreRunning()
		return ChatInterruptResponse{}, newChatError(http.StatusConflict, "active provider cannot be interrupted")
	}
	// Between a workflow's agent turns its checks run, with no provider turn to
	// interrupt: the chat's turn is cancelled instead.
	checking := false
	if err := interruptible.Interrupt(ctx); err != nil {
		checking = errors.Is(err, api.ErrNoActiveTurn) && workflowConfigured(c.rendered.Input.Workflow)
		if !checking {
			c.restoreRunning()
			return ChatInterruptResponse{}, err
		}
	}

	c.mu.Lock()
	c.interruptedTurn = turn
	c.queue = nil
	discarded := make([]string, 0, len(queued))
	for _, message := range queued {
		discarded = append(discarded, message.MessageID)
	}
	c.discarded = append(c.discarded, discarded...)
	c.state.Queued = nil
	c.state.DiscardedMessageIDs = append([]string(nil), c.discarded...)
	state = c.stateCopyLocked()
	turnCancel := c.turnCancel
	turnDone := c.turnDone
	c.mu.Unlock()
	c.stream.setChatState(state)
	if checking && turnCancel != nil {
		turnCancel()
	}
	go cancelTurnBackstop(turnDone, turnCancel)
	return ChatInterruptResponse{Status: "interrupting", DiscardedMessageIDs: discarded}, nil
}

// setPermissionMode switches the live run's posture through the provider and
// records it for the state frame and every later follow-up turn.
func (c *chatSession) setPermissionMode(ctx context.Context, mode api.PermissionMode) (ChatPermissionModeResponse, error) {
	if mode == "" || !mode.Valid() {
		return ChatPermissionModeResponse{}, newChatError(http.StatusBadRequest, fmt.Sprintf("invalid permission mode %q", mode))
	}
	c.mu.Lock()
	terminal, status, provider := c.terminal, c.state.Status, c.provider
	switchable := c.state.Capabilities.SetPermissionMode
	supported := slices.Contains(c.state.PermissionModes, mode)
	c.mu.Unlock()
	switch {
	case terminal:
		return ChatPermissionModeResponse{}, newChatError(http.StatusConflict, "run is terminal")
	case !switchable:
		return ChatPermissionModeResponse{}, c.cannotSwitch(api.ToolSetPermissionMode, "permission mode")
	case !supported:
		return ChatPermissionModeResponse{}, newChatError(http.StatusUnprocessableEntity,
			fmt.Sprintf("permission mode %q is not supported by the active runtime", mode))
	case provider == nil || status == "starting" || status == "stopping":
		return ChatPermissionModeResponse{}, newChatError(http.StatusConflict, "run is not ready for a permission mode change")
	}
	switcher, ok := api.ProviderAs[api.PermissionSwitchableProvider](provider)
	if !ok {
		return ChatPermissionModeResponse{}, fmt.Errorf("runtime %s declares a permission mode switch its provider does not implement", provider.GetRuntime())
	}
	if err := switcher.SetPermissionMode(ctx, mode); err != nil {
		return ChatPermissionModeResponse{}, err
	}
	c.mu.Lock()
	c.permissionMode = mode
	c.state.PermissionMode = mode
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)
	return ChatPermissionModeResponse{RunID: c.runID, PermissionMode: mode}, nil
}

func (c *chatSession) currentPermissionMode() api.PermissionMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.PermissionMode
}

func cancelTurnBackstop(done <-chan struct{}, cancel context.CancelFunc) {
	if cancel == nil {
		return
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		cancel()
	}
}

func (c *chatSession) stop() bool {
	c.mu.Lock()
	if c.terminal {
		c.mu.Unlock()
		return false
	}
	c.state.Status = "stopping"
	cancel := c.baseCancel
	queued := cancel == nil
	if queued {
		c.terminal = true
	}
	state := c.stateCopyLocked()
	handle := c.task
	c.mu.Unlock()
	c.stream.setChatState(state)
	c.stream.requestStop()
	if cancel != nil {
		cancel()
	}
	if queued {
		if handle != nil {
			handle.Cancel()
		}
		_, _ = c.failRun(errors.New("stopped"))
	}
	return true
}

func (c *chatSession) markRunning(sessionID string) {
	c.mu.Lock()
	c.state.Status = "running"
	runtime := c.provider.GetRuntime()
	c.state.Capabilities = personCapabilities(providerOf(runtime), runtime.Mode, c.rendered.Input.Permissions.Tools)
	c.setPermissionModesLocked(runtime)
	c.state.Model = firstNonEmpty(c.provider.GetModel(), c.state.Model)
	if sessionID != "" {
		c.state.SessionID = sessionID
	}
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)
}

func (c *chatSession) rememberSession(sessionID string) {
	c.mu.Lock()
	c.state.SessionID = sessionID
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)
	promptChats.bindSession(c, sessionID)
}

// persistTurn records a turn under its own run: succeeded, failed with the
// error that ended it, or cancelled when the person interrupted or stopped it.
func (c *chatSession) persistTurn(req ai.Request, turn chatTurn, turnErr error) error {
	c.mu.Lock()
	number := c.state.Turn
	c.recordedTurns++
	c.mu.Unlock()
	runID := c.turnRunID(number)
	rendered := c.rendered
	rendered.Input = req
	summary := turn.Summary
	done := promptrun.Completed{
		Resolved: promptResolution(rendered, req),
		Runtime:  api.Runtime{Provider: summary.Provider, Mode: api.RuntimeMode(summary.Mode)},
		Model:    summary.Model, ProviderSessionID: firstNonEmpty(summary.SessionID, c.sessionID()),
		Outcome: chatTurnOutcome(summary, turn.Interrupted || c.stream.wasStopped(), turnErr),
	}
	return c.record(rendered, runID, done)
}

// turnRunID is the admission key of one of the chat's turns.
func (c *chatSession) turnRunID(turn int) string {
	if turn > 1 {
		return fmt.Sprintf("%s-turn-%d", c.runID, turn)
	}
	return c.runID
}

// chatTurnOutcome is how a turn ended: cancelled when the person interrupted
// or stopped it, failed with the error that ended it, or answered.
func chatTurnOutcome(summary PromptRunSummary, cancelled bool, turnErr error) promptrun.Outcome {
	outcome := promptrun.Outcome{
		State: database.PromptRunStateSucceeded, Phase: database.PromptRunPhaseFinished,
		Text: summary.Text, JSON: summary.StructuredOutput,
	}
	if turnErr != nil {
		outcome.State, outcome.Phase, outcome.Error = database.PromptRunStateFailed, "", turnErr.Error()
	}
	if cancelled {
		outcome.State, outcome.Phase = database.PromptRunStateCancelled, database.PromptRunPhaseFinished
	}
	return outcome
}

// recording places every turn of one chat on the same session: the batch
// member's, the provider session it continues, or the chat's own. Its turns
// are chat runs, so they leave that session running between turns.
func (c *chatSession) recording(rendered PromptRenderResult, runID string) promptRecordingInput {
	return promptRecordingInput{Rendered: rendered, RunID: runID, Binding: c.binding, SessionID: c.admissionSessionID, Chat: true}
}

// recordFailedRun gives a batch chat that failed before any of its turns was
// recorded its run row. A chat with a recorded turn already has its record.
func (c *chatSession) recordFailedRun(err error) error {
	c.mu.Lock()
	recorded := c.recordedTurns > 0
	c.mu.Unlock()
	if c.binding == nil || recorded {
		return nil
	}
	return c.record(c.rendered, c.runID, unstartedRun(c.rendered, err))
}

func (c *chatSession) complete(t *task.Task, summary PromptRunSummary) PromptRunSummary {
	c.mu.Lock()
	c.terminal = true
	c.state.Summary = &summary
	c.mu.Unlock()
	promptChats.finish(c)
	c.stream.complete(summary)
	t.Success()
	return summary
}

func (c *chatSession) fail(t *task.Task, err error) (PromptRunSummary, error) {
	summary, err := c.failRun(err)
	_, _ = t.FailedWithError(err)
	return summary, err
}

func (c *chatSession) failRun(err error) (PromptRunSummary, error) {
	c.mu.Lock()
	c.terminal = true
	c.mu.Unlock()
	promptChats.finish(c)
	err = errors.Join(err, c.recordFailedRun(err))
	err = errors.Join(err, c.endSessions(err))
	summary := c.stream.fail(err.Error())
	return summary, err
}

func (c *chatSession) followUpRequest(base ai.Request, text string) ai.Request {
	req := base
	c.mu.Lock()
	req.Permissions.Mode = c.permissionMode
	if c.model != nil {
		req.Model = *c.model
	}
	c.mu.Unlock()
	req.Prompt.User = text
	req.Prompt.Attachments = nil
	req.Prompt.Schema = nil
	req.Prompt.SchemaJSON = nil
	req.Workflow = nil
	req.Setup = nil
	return req.WithoutExplicit("/prompt/attachments", "/prompt/schemaJSON", "/workflow", "/setup")
}

func (c *chatSession) publishUser(message ChatQueuedMessage) {
	c.stream.publish(session.Message{
		ID: message.MessageID, Role: "user",
		Parts: []session.Part{{Type: session.PartText, Text: message.Text}},
	})
}

func (c *chatSession) popQueueLocked() ChatQueuedMessage {
	message := c.queue[0]
	if message.ExpiresAt != nil {
		c.publishUser(message)
	}
	c.queue = c.queue[1:]
	c.state.Queued = append([]ChatQueuedMessage(nil), c.queue...)
	return message
}

func (c *chatSession) stateCopyLocked() ChatStateFrame {
	state := c.state
	state.Queued = append([]ChatQueuedMessage(nil), c.state.Queued...)
	state.DiscardedMessageIDs = append([]string(nil), c.state.DiscardedMessageIDs...)
	return state
}

func (c *chatSession) restoreRunning() {
	c.mu.Lock()
	c.state.Status = "running"
	state := c.stateCopyLocked()
	c.mu.Unlock()
	c.stream.setChatState(state)
}

func (c *chatSession) terminalState() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.terminal
}

func (c *chatSession) sessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.SessionID
}

func (c *chatSession) projection() (string, ChatCapabilities, *ChatStateFrame) {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.stateCopyLocked()
	return c.runID, state.Capabilities, &state
}

func closeProvider(provider ai.Provider) {
	if closer, ok := api.ProviderAs[api.CloseableProvider](provider); ok {
		if err := closer.Close(); err != nil {
			log.Errorf("close chat provider: %v", err)
		}
	}
}

// chatHTTPError is a chat failure with its HTTP status; fields, when set, ride
// beside `error` in a JSON body.
type chatHTTPError struct {
	status int
	msg    string
	fields map[string]any
	cause  error
}

func (e chatHTTPError) Error() string { return e.msg }

func (e chatHTTPError) Unwrap() error { return e.cause }

func newChatError(status int, message string) error {
	return chatHTTPError{status: status, msg: message}
}
