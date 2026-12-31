package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	osexec "os/exec"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/callertools"
	"github.com/flanksource/captain/pkg/ai/observation"
	aitools "github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/codexhome"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/clicky/exec"
	"github.com/flanksource/clicky/jsonrpc"
	"github.com/flanksource/commons/logger"
)

// log is the package-scoped logger for AI providers. Its level follows
// -v/--log-level and can be tuned with -Plog.level.ai=debug.
var log = logger.GetLogger("ai")

// CodexAppServer drives `codex app-server` over JSON-RPC 2.0 stdio (the codex
// app-server v2 schema: slash-delimited methods, camelCase params), replacing
// the one-shot `codex exec --json` path in codex_cli.go. Each Execute runs one
// turn (thread/start|resume + turn/start) and drains server notifications until
// turn/completed; the notification→ai.Event mapping lives in the pure,
// unit-testable mapAppServerNotification.
type CodexAppServer struct {
	modelMu sync.RWMutex // guards model, which SetModel changes between turns
	model   string
	cfg     ai.Config

	turnMu sync.Mutex // serializes turns; held by ExecuteStream, freed by its driver

	mu       sync.Mutex // guards the rpc/supervisor handles + the active turn
	sup      *exec.SupervisedProcess
	rpc      *jsonrpc.Client
	rpcDone  chan struct{} // closed by the rpc Run goroutine when the child exits
	active   *turnState
	threadID string
	// notifyMu serializes handleNotification and guards usage.
	notifyMu sync.Mutex
	usage    threadUsage
	// posture is the current run's approval policy. handleApproval runs on the
	// rpc read loop, not the turn goroutine, so it cannot reach the request; the
	// posture is recorded here when the turn starts.
	posture codexPosture
	// sandbox is the current run's isolation boundary, which a posture switch
	// must stay compatible with.
	sandbox *api.SandboxRef
	// permissionMode is a posture switched mid-session; it replaces the posture
	// of every later turn, the way Codex keeps a turn/start override for the
	// rest of the thread.
	permissionMode api.PermissionMode
	// runLabels is the host's identification of the current run, recorded here
	// for the same reason posture is: the spawn path cannot reach the request.
	runLabels map[string]string
	// codexHome is the CODEX_HOME the running server was started with: empty
	// for the user's, isolated for read-only or command restrictions. A process cannot
	// change it, so a later turn that needs the other is refused.
	codexHome codexhome.Home

	// control serves the thread's control socket once its id is known, and
	// gates cfg.OnApproval so another process can answer what the agent asks.
	control *control.Server

	callerToolsMu      sync.Mutex
	callerToolsRuntime *callertools.Runtime
	callerTools        *api.CallerToolEndpoint
	servedTools        []api.ToolDefinition
}

const (
	appServerStartTimeout = 30 * time.Second
	appServerInterruptTTL = 2 * time.Second
)

// NewCodexAppServer builds a codex app-server provider. The supervised process
// is started lazily on the first ExecuteStream.
func NewCodexAppServer(cfg ai.Config) (*CodexAppServer, error) {
	model := cfg.Model.Name
	if model == "" {
		model = CodexCLIDefaultModel
	}
	provider := &CodexAppServer{model: model, cfg: cfg}
	provider.control = control.NewServer(provider)
	provider.cfg.OnApproval = provider.control.Gate(cfg.OnApproval)
	if cfg.CallerTools != nil {
		endpoint := *cfg.CallerTools
		endpoint.Headers = cloneStringMap(cfg.CallerTools.Headers)
		provider.callerTools = &endpoint
		provider.servedTools = cfg.Tools
	}
	return provider, nil
}

func (c *CodexAppServer) GetModel() string {
	c.modelMu.RLock()
	defer c.modelMu.RUnlock()
	return c.model
}

// SetModel switches the thread's model: Codex takes it on turn/start, so a turn
// in flight finishes on the old one.
func (c *CodexAppServer) SetModel(_ context.Context, model string) error {
	if strings.TrimSpace(model) == "" {
		return fmt.Errorf("codex app-server: model is required")
	}
	c.modelMu.Lock()
	defer c.modelMu.Unlock()
	c.model = model
	return nil
}
func (c *CodexAppServer) GetRuntime() ai.Runtime    { return ai.RuntimeOf(ai.OpenAI, ai.ModeAgent) }
func (c *CodexAppServer) SupportsCallerTools() bool { return true }

var (
	_ api.ToolCapableProvider          = (*CodexAppServer)(nil)
	_ api.PermissionSwitchableProvider = (*CodexAppServer)(nil)
	_ api.ModelSwitchableProvider      = (*CodexAppServer)(nil)
	_ api.SteerableProvider            = (*CodexAppServer)(nil)
)

// Execute drains the streaming output into a buffered ai.Response. When the
// request carries a structured-output schema, the final agent message's JSON is
// unmarshalled into req.Prompt.Schema and surfaced as StructuredData (mirroring
// the genkit and claude-agent providers).
func (c *CodexAppServer) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	start := time.Now()
	events, err := c.ExecuteStream(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := CoalesceStreamForRuntime(ctx, ai.RuntimeOf(ai.OpenAI, ai.ModeAgent), c.GetModel(), events, start)
	if err != nil {
		return nil, err
	}
	if req.Prompt.Schema != nil {
		raw, _ := resp.StructuredData.(json.RawMessage)
		if err := ai.BindStructuredOutput(req.Prompt.Schema, raw); err != nil {
			return nil, err
		}
		resp.StructuredData = req.Prompt.Schema
		resp.Text = ""
	} else if len(req.Prompt.SchemaJSON) > 0 {
		// A pre-built JSON schema has no Go target to bind into; leave the raw
		// structured JSON on Text for tolerant decoders.
		if raw, ok := resp.StructuredData.(json.RawMessage); ok && len(raw) > 0 {
			resp.Text = string(raw)
		}
	}
	return resp, nil
}

// codexOutputSchema derives the JSON schema codex should constrain the final
// message to (a reflected Go struct or a verbatim Prompt.SchemaJSON), or nil for
// a text-mode request. A non-struct target fails loudly rather than silently
// dropping the schema.
func codexOutputSchema(req ai.Request) (json.RawMessage, error) {
	schema, err := ai.SchemaJSONForRuntime(ai.OpenAI, ai.ModeAgent, req.Prompt)
	if err != nil {
		return nil, fmt.Errorf("codex app-server: cannot derive structured-output schema: %w", err)
	}
	return schema, nil
}

// ExecuteStream runs a single turn; the channel closes on turn/completed, a
// fatal error, ctx cancellation, or a child crash.
func (c *CodexAppServer) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	schema, err := codexOutputSchema(req)
	if err != nil {
		return nil, err
	}

	if err := c.control.Preflight(); err != nil {
		return nil, fmt.Errorf("codex app-server: session control socket: %w", err)
	}
	if err := c.prepareCallerTools(req); err != nil {
		return nil, err
	}
	if _, err := translateCodexSandbox(api.RuntimeOf(api.OpenAI, api.ModeAgent), req); err != nil {
		return nil, err
	}
	codexHome, err := codexRunHome(req)
	if err != nil {
		return nil, fmt.Errorf("codex app-server: %w", err)
	}
	if codexHome.Path != "" && !req.Permissions.EffectiveAccess().ReadOnly() {
		cwd, err := codexRunCwd(req)
		if err != nil {
			return nil, err
		}
		if err := codexhome.CheckPolicy(ctx, codexHome.Path, cwd); err != nil {
			if errors.Is(err, osexec.ErrNotFound) {
				return nil, fmt.Errorf("%w: %w", ai.ErrCLINotFound, err)
			}
			return nil, fmt.Errorf("codex app-server: %w", err)
		}
	}
	req = c.beginTurn(req)
	if err := c.ensureStarted(ctx, codexHome); err != nil {
		c.turnMu.Unlock()
		return nil, err
	}
	c.mu.Lock()
	rpcDone := c.rpcDone
	c.mu.Unlock()

	questionCtx, cancelQuestions := context.WithCancel(ctx)
	ts := &turnState{
		ctx:             questionCtx,
		cancelQuestions: cancelQuestions,
		ch:              make(chan ai.Event, 16),
		usage:           &ai.Usage{},
		model:           c.GetModel(),
		streamed:        map[string]string{},
		toolOutput:      map[string]string{},
		terminal:        make(chan struct{}),
		started:         make(chan struct{}),
		outputSchema:    schema,
		req:             req,
	}
	c.setActive(ts)

	go c.driveTurn(ctx, req, ts, rpcDone)
	return ts.ch, nil
}

// driveTurn issues thread/start|resume + turn/start, then waits for completion,
// ctx cancellation, or a child crash.
func (c *CodexAppServer) driveTurn(ctx context.Context, req ai.Request, ts *turnState, rpcDone <-chan struct{}) {
	defer c.turnMu.Unlock()

	threadID, err := c.startThread(ctx, req)
	if err != nil {
		c.failTurn(ts, err)
		return
	}
	turnID, err := c.startTurn(ctx, req, threadID, ts.outputSchema)
	if err != nil {
		c.failTurn(ts, err)
		return
	}
	ts.setIDs(threadID, turnID)

	select {
	case <-ts.terminal:
	case <-ctx.Done():
		c.interrupt(threadID, turnID)
		c.teardown(true) // ctx cancel tears the server down (best-effort)
		ts.flushToolResults()
		ts.send(ai.Event{Kind: ai.EventError, Error: "codex app-server: turn cancelled", Model: c.GetModel()})
	case <-rpcDone:
		c.teardown(false) // child crashed; surface, never silently retry
		ts.flushToolResults()
		ts.send(ai.Event{Kind: ai.EventError, Error: "codex app-server exited unexpectedly", Model: c.GetModel()})
	}
	c.clearActive(ts)
	ts.finish()
}

func (c *CodexAppServer) failTurn(ts *turnState, err error) {
	c.clearActive(ts)
	ts.send(ai.Event{Kind: ai.EventError, Error: extractCodexErrorText(err.Error()), Model: c.GetModel()})
	ts.finish()
}

// beginTurn takes the turn lock and records this run's approval posture under
// it. The posture must be recorded before the process can send an approval
// request — the rpc read loop is already live for a resumed provider, and a
// stale posture would answer this run's approvals from the last run's policy —
// but never before the lock: a second, more permissive ExecuteStream queued
// behind an in-flight turn would otherwise overwrite the posture that turn's
// approvals are still being judged against. driveTurn releases turnMu.
//
// A posture switched mid-session replaces the request's, so the returned request
// is the one the turn must run.
func (c *CodexAppServer) beginTurn(req ai.Request) ai.Request {
	c.turnMu.Lock()
	c.mu.Lock()
	if c.permissionMode != "" {
		req.Permissions.Mode = c.permissionMode
	}
	c.sandbox = req.Sandbox
	c.posture = postureFor(req)
	c.mu.Unlock()
	c.rememberRunLabels(req)
	req.Prompt.AppendSystem = strings.Join([]string{req.Prompt.AppendSystem, ai.QuestionInstructions(ai.QuestionChannel{
		Native: "request_user_input", Tools: c.servedTools,
		NativeAvailable:         c.cfg.OnApproval != nil && req.Permissions.Mode == api.PermissionPlan && req.Permissions.Tools.AllowsQuestions(api.OpenAI),
		CallerApprovalAvailable: c.cfg.CallerTools != nil || c.cfg.OnApproval != nil,
	})}, "\n\n")
	return req
}

// SetPermissionMode switches the thread's posture. Captain's own approval
// answers change at once; Codex accepts approval policy and reviewer only on
// turn/start, so its side of the posture takes effect from the next turn.
func (c *CodexAppServer) SetPermissionMode(_ context.Context, mode api.PermissionMode) error {
	if mode == "" {
		return fmt.Errorf("codex app-server: permission mode is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := api.TranslateCodexSandbox(api.RuntimeOf(api.OpenAI, api.ModeAgent), c.sandbox, mode); err != nil {
		return err
	}
	c.permissionMode = mode
	run := c.posture.run
	run.Sandbox, run.Permissions.Mode = c.sandbox, mode
	c.posture = postureFor(run)
	return nil
}

func (c *CodexAppServer) setActive(ts *turnState) { c.mu.Lock(); c.active = ts; c.mu.Unlock() }

func (c *CodexAppServer) setPosture(p codexPosture) { c.mu.Lock(); c.posture = p; c.mu.Unlock() }

func (c *CodexAppServer) currentPosture() codexPosture {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.posture
}
func (c *CodexAppServer) currentTurn() *turnState { c.mu.Lock(); defer c.mu.Unlock(); return c.active }
func (c *CodexAppServer) client() *jsonrpc.Client { c.mu.Lock(); defer c.mu.Unlock(); return c.rpc }

func (c *CodexAppServer) clearActive(ts *turnState) {
	c.mu.Lock()
	if c.active == ts {
		c.active = nil
	}
	c.mu.Unlock()
}

// ensureStarted lazily spawns the supervised server, binds the JSON-RPC client
// to its stdio, and performs the initialize handshake (serialized by turnMu).
func (c *CodexAppServer) ensureStarted(ctx context.Context, codexHome codexhome.Home) error {
	if c.client() != nil {
		if c.codexHome != codexHome {
			return fmt.Errorf("codex app-server: this session's server runs with CODEX_HOME %q but the turn needs %q; memory, access and command restrictions cannot change within a session", c.codexHome.Path, codexHome.Path)
		}
		return nil
	}
	c.codexHome = codexHome
	if _, err := osexec.LookPath("codex"); err != nil {
		return fmt.Errorf("%w: %v", ai.ErrCLINotFound, err)
	}

	ready := make(chan error, 1)
	var process *exec.Process
	sup := newCodexAppServerProcess(c.cfg, codexHome).WithStdioPipe().Supervise(exec.SuperviseOptions{
		// No restart: a crash surfaces as EventError, never a silent retry.
		RestartPolicy: exec.RestartNo,
		Task:          c.taskIdentity(),
		OnStarted: func(p *exec.Process) {
			process = p
			rpc := jsonrpc.New(jsonrpc.Options{Out: p.Stdin(), In: p.StdoutReader(), OmitVersion: true, Handlers: jsonrpc.Handlers{
				OnNotification: c.handleNotification,
				OnRequest:      c.handleApproval,
			}})
			rpcDone := make(chan struct{})
			go func() { _ = rpc.Run(context.Background()); close(rpcDone) }()
			c.mu.Lock()
			c.rpc, c.rpcDone = rpc, rpcDone
			c.mu.Unlock()
			// Handshake must not block the supervise loop (see OnStarted doc).
			go func() { ready <- c.handshake(ctx, rpc) }()
		},
	})
	c.mu.Lock()
	c.sup = sup
	c.mu.Unlock()
	log.Debugf("[codex-appserver] starting codex app-server")
	sup.Start()

	select {
	case err := <-ready:
		if err != nil {
			if process != nil {
				err = appServerProcessError(err, process.GetStderr())
			}
			c.teardown(true)
			return err
		}
		return nil
	case <-ctx.Done():
		c.teardown(true)
		return ctx.Err()
	case <-time.After(appServerStartTimeout):
		c.teardown(true)
		return fmt.Errorf("codex app-server: timed out waiting for initialize handshake")
	}
}

// handshake performs the required initialize → initialized exchange (any request
// before it errors "Not initialized" server-side).
func (c *CodexAppServer) handshake(ctx context.Context, rpc *jsonrpc.Client) error {
	params := map[string]any{
		"clientInfo":   map[string]string{"name": "captain", "version": "dev"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}
	if _, err := rpc.Call(ctx, "initialize", params); err != nil {
		return fmt.Errorf("codex app-server initialize: %w", err)
	}
	if err := rpc.Notify("initialized", nil); err != nil {
		return fmt.Errorf("codex app-server initialized notify: %w", err)
	}
	return nil
}

// teardown clears the rpc/supervisor handles so the next ExecuteStream lazily
// restarts; it stops the process only when stop is true (a crash already ended it).
func (c *CodexAppServer) teardown(stop bool) {
	c.mu.Lock()
	sup := c.sup
	c.sup, c.rpc, c.rpcDone, c.threadID = nil, nil, nil, ""
	c.mu.Unlock()
	if stop && sup != nil {
		sup.Stop()
	}
}

func (c *CodexAppServer) startThread(ctx context.Context, req ai.Request) (string, error) {
	rpc := c.client()
	if rpc == nil {
		return "", fmt.Errorf("codex app-server: not started")
	}
	c.mu.Lock()
	threadID := c.threadID
	c.mu.Unlock()
	if threadID != "" {
		return threadID, nil
	}
	if req.SessionID != "" {
		params, err := buildResumeParams(req, c.callerTools)
		if err != nil {
			return "", err
		}
		c.applyApprovalPolicy(params)
		raw, err := rpc.Call(ctx, "thread/resume", params)
		if err != nil {
			return "", err
		}
		threadID = firstNonEmpty(parseAppServerNotif(raw).threadID(), req.SessionID)
		return threadID, c.bindThread(threadID)
	}
	params, err := buildThreadStartParams(c.GetModel(), req, c.callerTools)
	if err != nil {
		return "", err
	}
	c.applyApprovalPolicy(params)
	raw, err := rpc.Call(ctx, "thread/start", params)
	if err != nil {
		return "", err
	}
	threadID = parseAppServerNotif(raw).threadID()
	if threadID == "" {
		return "", fmt.Errorf("codex app-server: thread/start returned no thread id")
	}
	return threadID, c.bindThread(threadID)
}

func (c *CodexAppServer) rememberThread(threadID string) {
	c.mu.Lock()
	c.threadID = threadID
	c.mu.Unlock()
}

// bindThread records the thread the server runs and serves its control socket.
func (c *CodexAppServer) bindThread(threadID string) error {
	c.rememberThread(threadID)
	if err := c.control.Bind(threadID); err != nil {
		return fmt.Errorf("codex app-server: thread %s control socket: %w", threadID, err)
	}
	return nil
}

func (c *CodexAppServer) startTurn(ctx context.Context, req ai.Request, threadID string, outputSchema json.RawMessage) (string, error) {
	rpc := c.client()
	if rpc == nil {
		return "", fmt.Errorf("codex app-server: not started")
	}
	params, err := buildTurnStartParams(c.GetModel(), req, threadID, outputSchema)
	if err != nil {
		return "", err
	}
	c.applyApprovalPolicy(params)
	effort, present := params["effort"].(string)
	observation.RecordReasoningDispatch(ctx, "codex.turn/start", present, effort)
	raw, err := rpc.Call(ctx, "turn/start", params)
	if err != nil {
		return "", err
	}
	if t := parseAppServerNotif(raw).Turn; t != nil {
		return t.ID, nil
	}
	return "", nil
}

// interrupt best-effort cancels the in-flight turn using a fresh short context
// because the caller's ctx is already cancelled.
func (c *CodexAppServer) interrupt(threadID, turnID string) {
	rpc := c.client()
	if rpc == nil || threadID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), appServerInterruptTTL)
	defer cancel()
	_, _ = rpc.Call(ctx, "turn/interrupt", map[string]string{"threadId": threadID, "turnId": turnID})
}

func (c *CodexAppServer) Interrupt(ctx context.Context) error {
	ts := c.currentTurn()
	if ts == nil {
		return fmt.Errorf("codex app-server: %w to interrupt", api.ErrNoActiveTurn)
	}
	if held := ts.releaseHeld(); held != nil {
		c.handleNotification("turn/completed", held)
		return nil
	}
	threadID, turnID, err := ts.waitIDs(ctx)
	if err != nil {
		return err
	}
	rpc := c.client()
	if rpc == nil {
		return fmt.Errorf("codex app-server: not started")
	}
	if _, err := rpc.Call(ctx, "turn/interrupt", map[string]string{"threadId": threadID, "turnId": turnID}); err != nil {
		return fmt.Errorf("codex app-server interrupt failed: %w", err)
	}
	return nil
}

// Steer adds req's input to the running turn through turn/steer; Codex refuses
// it unless the turn named is still the one running.
func (c *CodexAppServer) Steer(ctx context.Context, req api.Spec) error {
	ts := c.currentTurn()
	if ts == nil {
		return fmt.Errorf("codex app-server: %w to steer", api.ErrNoActiveTurn)
	}
	threadID, turnID, err := ts.waitIDs(ctx)
	if err != nil {
		return err
	}
	input, err := codexUserInput(req)
	if err != nil {
		return fmt.Errorf("codex app-server steer: %w", err)
	}
	rpc := c.client()
	if rpc == nil {
		return fmt.Errorf("codex app-server: not started")
	}
	if _, err := rpc.Call(ctx, "turn/steer", map[string]any{"threadId": threadID, "expectedTurnId": turnID, "input": input}); err != nil {
		if codexhome.SteeringUnavailable(err) {
			return fmt.Errorf("%w: %w", api.ErrNoActiveTurn, err)
		}
		return fmt.Errorf("codex app-server steer failed: %w", err)
	}
	return nil
}

func (c *CodexAppServer) Close() error {
	c.teardown(true)
	controlErr := c.control.Close()
	if c.callerToolsRuntime != nil {
		return errors.Join(controlErr, c.callerToolsRuntime.Close())
	}
	return controlErr
}

func (c *CodexAppServer) prepareCallerTools(req ai.Request) error {
	c.callerToolsMu.Lock()
	defer c.callerToolsMu.Unlock()
	if c.callerTools != nil {
		return c.callerTools.Validate()
	}
	if len(c.cfg.Tools) == 0 {
		return nil
	}
	definitions, err := aitools.ResolveDefinitions(c.cfg.Tools, aitools.ResolveOptions{Preferences: req.ToolPreferences, Policy: req.ToolPolicy})
	if err != nil {
		return fmt.Errorf("codex app-server caller tools: %w", err)
	}
	if len(definitions) == 0 {
		return nil
	}
	options, err := c.callerToolOptions(req, definitions)
	if err != nil {
		return err
	}
	runtime, err := callertools.New(options)
	if err != nil {
		return fmt.Errorf("start codex app-server caller tools: %w", err)
	}
	endpoint := runtime.Endpoint()
	c.callerToolsRuntime = runtime
	c.callerTools = &endpoint
	c.servedTools = definitions
	return nil
}

func (c *CodexAppServer) callerToolOptions(req ai.Request, definitions []api.ToolDefinition) (callertools.Options, error) {
	approvalTimeout, err := req.Permissions.ParseApprovalTimeout()
	if err != nil {
		return callertools.Options{}, fmt.Errorf("codex app-server caller tools: %w", err)
	}
	return callertools.Options{
		// Owned by the provider, which outlives any one request.
		Context: context.Background(),
		ContextForCall: func() context.Context {
			if turn := c.currentTurn(); turn != nil {
				return turn.ctx
			}
			return nil
		},
		Definitions:     definitions,
		OnApproval:      c.cfg.OnApproval,
		SessionID:       firstNonEmpty(c.cfg.CaptainSessionID, req.SessionID, c.cfg.SessionID),
		ApprovalTimeout: approvalTimeout,
	}, nil
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

// handleNotification routes one notification to the active turn. It runs on the
// rpc Run goroutine (notifications dispatch sequentially). Pending tool results
// also synchronize with driveTurn's cancellation and process-exit paths. A held
// turn/completed is handled again by whoever closes its last question, so the
// lock keeps it apart from a notification still arriving.
func (c *CodexAppServer) handleNotification(method string, params json.RawMessage) {
	c.notifyMu.Lock()
	defer c.notifyMu.Unlock()
	ts := c.currentTurn()
	if ts == nil {
		return
	}
	if !ts.ownsThread(parseAppServerNotif(params).threadID()) {
		return
	}
	ctx := appServerEventContext{Model: ts.model, Usage: ts.usage, UsagePresent: &ts.usagePresent, Context: &ts.context}
	if ts.recordFileChange(method, params) {
		return
	}
	switch method {
	case "item/agentMessage/delta":
		notification := parseAppServerNotif(params)
		if notification.ItemID != "" {
			ts.streamed[notification.ItemID] += notification.Delta
		}
		if len(ts.outputSchema) > 0 {
			return
		}
	case "rawResponseItem/completed":
		// Codex emits raw command output after item/completed and before turn/completed.
		if toolCallID, output, ok := appServerRawCommandOutput(params); ok {
			ts.receiveCompleteToolOutput(toolCallID, output)
		}
		return
	case "item/commandExecution/outputDelta":
		n := parseAppServerNotif(params)
		if n.ItemID != "" && n.Delta != "" {
			ts.toolOutput[n.ItemID] += n.Delta
			// The full output is still buffered for the tool result; this only
			// reports where a long command has got to, so a turn spent inside a
			// build is not silent for its whole length.
			if ev, ok := ts.toolProgressEvent(n.ItemID); ok {
				ts.send(ev)
			}
		}
		return
	case "item/completed":
		// The completed agent message carries the full text (structured runs use it
		// as the validated JSON result). Capture it, then drop the duplicate so
		// CoalesceStream / renderers don't double-count already-streamed deltas.
		if it := parseAppServerNotif(params).Item; it != nil && it.Type == "agentMessage" {
			if it.Delivery == "async" {
				ts.send(ai.Event{Kind: ai.EventText, Text: "\n\n" + it.Text + "\n\n", Model: ts.model})
				if len(it.Questions) > 0 {
					ts.openQuestion()
					// Not here: the answer takes as long as the person does, and
					// this goroutine reads every other message of the turn.
					go c.answerAsyncQuestion(ts, it)
				}
				return
			}
			ts.lastAgentMessage = it.Text
			if len(ts.outputSchema) > 0 {
				return
			}
		}
		remainder, streamed, err := appServerAgentMessageRemainder(params, ts.streamed)
		if err != nil {
			ts.send(ai.Event{Kind: ai.EventError, Error: err.Error(), Model: ts.model})
			return
		}
		if streamed {
			if remainder != "" {
				ts.send(ai.Event{Kind: ai.EventText, Text: remainder, Model: ts.model})
			}
			return
		}
		if it := parseAppServerNotif(params).Item; it != nil {
			ctx.ToolOutput = ts.toolOutput[it.ID]
			delete(ts.toolOutput, it.ID)
		}
	case "thread/tokenUsage/updated":
		if n := parseAppServerNotif(params); n.TokenUsage != nil {
			_, turnID := ts.ids()
			c.usage.update(n, turnID)
			ctx.Reported = c.usage.reported
		}
	case "turn/completed":
		if ts.holdForAnswer(params) {
			return
		}
	}
	terminal := method == "turn/completed" || appServerErrorIsFatal(method, params)
	if terminal {
		ts.flushToolResults()
	}
	if ev, ok := mapAppServerNotification(method, params, ctx); ok {
		if ev.Kind == ai.EventResult && len(ts.outputSchema) > 0 {
			ev.StructuredData = json.RawMessage(ts.lastAgentMessage)
		}
		if ev.Kind == ai.EventResult {
			c.usage.reported = c.usage.total
		}
		// Codex reports tokens but never a price, so a consumer reading the event
		// saw a free run. The loop backfills the same way for its own rollup; doing
		// it here as well means the event and the rollup agree instead of one of
		// them reading zero.
		if ev.Kind == ai.EventResult && ev.CostUSD == 0 && ev.Usage != nil {
			modelProvider, _ := c.GetRuntime().ModelProvider()
			model := firstNonEmpty(ev.Model, c.GetModel())
			ev.CostUSD = ai.PriceUsage(modelProvider, model, *ev.Usage, 0).Total()
		}
		if ev.Kind == ai.EventToolUse {
			ts.rememberToolName(ev.ToolCallID, ev.Tool)
		}
		if method == "item/completed" && ev.Kind == ai.EventToolResult {
			it := parseAppServerNotif(params).Item
			if it != nil && it.Type == "commandExecution" {
				ts.queueToolResult(ev)
				return
			}
		}
		ts.send(ev)
	}
	if terminal {
		c.clearActive(ts)
		ts.signalTerminal()
	}
}

// --- turn state ------------------------------------------------------------

// turnState is the routing target for one turn's server notifications. send and
// finish are guarded so a late notification can never send on a closed channel;
// terminal doubles as the "stop sending" signal that unblocks a blocked send.
// compile-time assertion: the provider satisfies the streaming interface.
// The pure mapping, parse structs, and request-param builders live in the
// sibling codex_appserver_protocol.go (same package).
var _ ai.StreamingProvider = (*CodexAppServer)(nil)
