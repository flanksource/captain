// Package claudeagent implements captain's claude-agent provider: the Claude
// Agent SDK run as a long-lived clicky-supervised TypeScript process, spoken to
// over JSON-RPC stdio. It replaces the one-shot `claude -p` claude_cli provider
// for agentic, multi-turn, tool-using runs.
//
// One supervised tsx process per Provider hosts a single SDK query() session.
// It is started lazily on the first ExecuteStream (which provisions the agent
// dir, installs deps, binds a jsonrpc.Client to the child's stdio, and sends the
// initialize handshake). Each ExecuteStream pushes one user turn over the
// JSON-RPC `prompt` method and streams the resulting notifications back as
// ai.Events; turns are serialized so the single SDK session stays consistent.
//
// pkg/ai/provider/init.go registers claudeagent.New for (anthropic, agent).
package claudeagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/callertools"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/clicky/exec"
	"github.com/flanksource/clicky/jsonrpc"
	"github.com/flanksource/commons/logger"
)

// log is the package-scoped logger for AI providers. Its level follows
// -v/--log-level and can be tuned with -Plog.level.ai=debug.
var log = logger.GetLogger("ai")

// JSON-RPC request methods sent to agent.ts.
const (
	methodInitialize = "initialize"
	methodPrompt     = "prompt"
	methodInterrupt  = "interrupt"
	methodShutdown   = "shutdown"
	// methodSetPermissionMode switches the live query's posture (Query.setPermissionMode).
	methodSetPermissionMode = "set_permission_mode"
	// methodSetModel switches the live query's model (Query.setModel).
	methodSetModel = "set_model"
)

// methodCanUseTool is the server→client request agent.ts sends to broker a
// tool-permission decision (the stream-json control protocol's can_use_tool).
const methodCanUseTool = "can_use_tool"

const (
	defaultModel     = "claude-sonnet-5-6"
	errorOutputLimit = 16 * 1024
	// initTimeout bounds the initialize handshake (after provisioning). The npm
	// install / tsx cold start happen synchronously before this window.
	initTimeout = 2 * time.Minute
	// initCallTimeout bounds the single initialize Call once stdio is bound.
	initCallTimeout = 90 * time.Second
	// processOutputDrain bounds how long a terminal diagnostic waits for the
	// child's stderr to catch up with the failure already announced on stdout.
	// The two pipes carry no ordering guarantee between them, so the wait is the
	// only way to reconcile them; it ends as soon as stderr lands or the child
	// exits, and only an error that truly wrote nothing pays the full bound.
	processOutputDrain = 250 * time.Millisecond
	processOutputPoll  = 5 * time.Millisecond
	// shutdownExitGrace bounds how long Close waits for a bridge that
	// acknowledged shutdown to exit (it flushes stdout, then exits ~50ms later)
	// before the supervisor stops it.
	shutdownExitGrace = 2 * time.Second
)

// safeEditAllowlist is the curated allowlist applied by --edit. It is kept local
// so this package never imports pkg/ai/provider (which imports claudeagent back).
var safeEditAllowlist = []string{"Read", "Edit", "Write", "Glob", "Grep"}

// Provider must satisfy ai.StreamingProvider so init.go can register New for
// the (anthropic, agent) runtime.
var _ ai.StreamingProvider = (*Provider)(nil)

// newAgentProcess builds the supervised child command. It is a package var so
// tests can substitute a fake JSON-RPC server without npm or a claude binary.
var newAgentProcess = func(provider *Provider) (*exec.Process, error) {
	agentDir, err := prepareAgentDir()
	if err != nil {
		return nil, err
	}
	if err := ensureDependencies(agentDir, sharedAgentDir); err != nil {
		return nil, err
	}
	tsxPath, err := findTsx(agentDir)
	if err != nil {
		return nil, err
	}
	agentTSPath := agentDir + string(os.PathSeparator) + "agent.ts"
	log.Debugf("[claude-agent] exec: %s %s (cwd=%s)", tsxPath, agentTSPath, agentDir)
	return exec.NewExec(tsxPath, agentTSPath).
		WithCwd(agentDir).
		WithStdioPipe().
		WithEnv(agentProcessEnv(provider.cfg, os.Environ())), nil
}

// Provider drives a supervised Claude Agent SDK process over JSON-RPC.
type Provider struct {
	modelMu sync.RWMutex // guards model, which SetModel changes mid-session
	model   string
	cfg     ai.Config

	baseCtx    context.Context
	baseCancel context.CancelFunc

	startOnce sync.Once
	initMu    sync.Mutex
	initDone  chan struct{}
	initErr   error

	procExited     chan struct{}
	procExitedOnce sync.Once

	procMu sync.RWMutex
	proc   *exec.Process
	sup    *exec.SupervisedProcess
	rpc    *jsonrpc.Client

	turnMu sync.Mutex // serializes turns (single SDK session)

	activeMu sync.Mutex
	active   *turnState

	// reportedCost is the part of the SDK session's running cost that delivered
	// results have carried. It belongs to the notification goroutine.
	reportedCost float64

	sessMu    sync.Mutex
	sessionID string

	// control serves the session's control socket once its id is known, and
	// gates cfg.OnApproval so another process can answer what the agent asks.
	control *control.Server

	// sessionSchema is the JSON schema the SDK query() session was initialized
	// with (nil = text mode). The SDK's outputFormat is a session-level option,
	// so it is pinned from the first turn and every later turn must match it.
	sessionSchemaOnce sync.Once
	sessionSchema     json.RawMessage

	callerToolsMu      sync.Mutex
	callerToolsRuntime *callertools.Runtime
	callerTools        *api.CallerToolEndpoint
	servedTools        []api.ToolDefinition
}

// New builds a claude-agent provider. The supervised process is started lazily
// on the first ExecuteStream.
func New(cfg ai.Config) (*Provider, error) {
	model := cfg.Model.Name
	if model == "" {
		model = defaultModel
	}
	ctx, cancel := context.WithCancel(context.Background())
	provider := &Provider{
		model:      model,
		cfg:        cfg,
		baseCtx:    ctx,
		baseCancel: cancel,
		initDone:   make(chan struct{}),
		procExited: make(chan struct{}),
	}
	provider.control = control.NewServer(provider)
	provider.cfg.OnApproval = provider.control.Gate(cfg.OnApproval)
	if cfg.CallerTools != nil {
		endpoint := *cfg.CallerTools
		endpoint.Headers = cloneHeaders(cfg.CallerTools.Headers)
		provider.callerTools = &endpoint
		provider.servedTools = cfg.Tools
	}
	return provider, nil
}

func (p *Provider) GetModel() string {
	p.modelMu.RLock()
	defer p.modelMu.RUnlock()
	return p.model
}
func (p *Provider) GetRuntime() ai.Runtime    { return ai.RuntimeOf(ai.Anthropic, ai.ModeAgent) }
func (p *Provider) SupportsCallerTools() bool { return true }

var (
	_ api.ToolCapableProvider     = (*Provider)(nil)
	_ api.ModelSwitchableProvider = (*Provider)(nil)
)

// Execute drains its own ExecuteStream into a buffered ai.Response. When the
// request carries a structured-output schema, the validated JSON the SDK
// returns is unmarshalled into req.Prompt.Schema and surfaced as StructuredData
// (mirroring the genkit provider).
func (p *Provider) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	start := time.Now()
	events, err := p.ExecuteStream(ctx, req)
	if err != nil {
		return nil, err
	}

	var (
		text       strings.Builder
		usage      ai.Usage
		sessionID  string
		structured json.RawMessage
		subtype    string
		success    = true
		sawResult  bool
		lastErr    string
		outcome    ai.TerminalOutcomeTracker
		outcomeErr error
	)
	for ev := range events {
		if outcomeErr == nil {
			outcomeErr = outcome.Observe(ev)
		}
		switch ev.Kind {
		case ai.EventText:
			text.WriteString(ev.Text)
		case ai.EventSystem:
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
		case ai.EventResult:
			sawResult = true
			success = ev.Success
			if ev.Usage != nil {
				usage = *ev.Usage
			}
			if ev.SessionID != "" {
				sessionID = ev.SessionID
			}
			if len(ev.StructuredData) > 0 {
				structured = ev.StructuredData
			}
			if s, ok := ev.Input["subtype"].(string); ok {
				subtype = s
			}
		case ai.EventError:
			lastErr = ev.Error
		}
	}
	if outcomeErr != nil {
		return nil, fmt.Errorf("claude-agent: invalid terminal outcome: %w", outcomeErr)
	}

	if !sawResult && lastErr != "" {
		return nil, fmt.Errorf("%w: %s", ai.ErrCLIExecutionFailed, lastErr)
	}
	if sawResult && !success {
		return nil, p.resultError(req, subtype, lastErr)
	}

	resp := &ai.Response{
		Text:            text.String(),
		Model:           p.GetModel(),
		Runtime:         ai.RuntimeOf(ai.Anthropic, ai.ModeAgent),
		Usage:           usage,
		Duration:        time.Since(start),
		TerminalOutcome: outcome.Outcome(),
	}
	if sessionID != "" {
		resp.Raw = map[string]any{"session_id": sessionID}
	}
	if outcome.Outcome() != nil {
		return resp, nil
	}
	if req.Prompt.Schema != nil {
		if err := ai.BindStructuredOutput(req.Prompt.Schema, structured); err != nil {
			return nil, err
		}
		resp.StructuredData = req.Prompt.Schema
		resp.Text = ""
	} else if len(req.Prompt.SchemaJSON) > 0 && len(structured) > 0 {
		// A pre-built JSON schema has no Go target to bind into; surface the raw
		// structured JSON and leave it on Text for tolerant decoders.
		resp.StructuredData = structured
		resp.Text = string(structured)
	}
	return resp, nil
}

// resultError builds the failure error for a turn that finished with is_error.
// A structured-output run that exhausted its validation retries reports a
// schema-validation failure so the caller can tell it apart from an agent crash.
func (p *Provider) resultError(req ai.Request, subtype, lastErr string) error {
	if req.Prompt.Schema != nil && subtype == "error_max_structured_output_retries" {
		return fmt.Errorf("%w: claude-agent could not produce output matching the schema after its retry limit", ai.ErrSchemaValidation)
	}
	msg := lastErr
	if msg == "" {
		msg = "claude-agent returned is_error=true"
	}
	return fmt.Errorf("%w: %s", ai.ErrCLIExecutionFailed, msg)
}

// ExecuteStream pushes one user turn to the SDK session and streams the mapped
// events back. Turns are serialized via turnMu so the single SDK session is
// never driven by two prompts at once.
func (p *Provider) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	// claude-agent advertises tool-policy support, but only for allow/deny:
	// initializeParams has no way to express the policies the guard rejects.
	if err := api.RequireToolPolicySupport(api.Anthropic, api.ModeAgent, req.Permissions); err != nil {
		return nil, err
	}
	schema, err := requestSchemaJSON(req)
	if err != nil {
		return nil, err
	}
	// The SDK's outputFormat is fixed for the whole query() session, so the first
	// turn pins the schema and every later turn must match it (a text turn on a
	// structured session, or a differing schema, cannot be honoured).
	p.sessionSchemaOnce.Do(func() { p.sessionSchema = schema })

	if err := p.control.Preflight(); err != nil {
		return nil, fmt.Errorf("claude-agent: session control socket: %w", err)
	}
	if err := p.prepareCallerTools(req); err != nil {
		return nil, err
	}
	if err := p.ensureStarted(req); err != nil {
		return nil, err
	}
	if !bytes.Equal(schema, p.sessionSchema) {
		return nil, fmt.Errorf("claude-agent: structured-output schema is fixed when the session starts and cannot change between turns")
	}

	events := make(chan ai.Event, 16)
	go p.runTurn(ctx, req, events)
	return events, nil
}

// requestSchemaJSON derives the JSON schema captain sends to the SDK from the
// request's structured-output target (a reflected Go struct or a verbatim
// Prompt.SchemaJSON), or nil for a text-mode request. A non-struct target fails
// loudly rather than silently dropping the schema.
func requestSchemaJSON(req ai.Request) (json.RawMessage, error) {
	schema, err := ai.SchemaJSONForRuntime(ai.Anthropic, ai.ModeAgent, req.Prompt)
	if err != nil {
		return nil, fmt.Errorf("claude-agent: cannot derive structured-output schema: %w", err)
	}
	return schema, nil
}

// Close shuts the SDK session down (best-effort shutdown RPC), stops the
// supervised process, and cancels the provider's base context.
//
// A bridge that acknowledges shutdown exits on its own; Stop is only the
// fallback. Stopping a process the supervisor still sees running records its
// task as cancelled, so a clean run would otherwise always end "failed".
func (p *Provider) Close() error {
	if p.rpc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := p.rpc.Call(ctx, methodShutdown, nil)
		cancel()
		if err == nil {
			select {
			case <-p.procExited:
			case <-time.After(shutdownExitGrace):
			}
		}
	}
	if p.sup != nil {
		p.sup.Stop()
	}
	if p.baseCancel != nil {
		p.baseCancel()
	}
	controlErr := p.control.Close()
	if p.callerToolsRuntime != nil {
		return errors.Join(controlErr, p.callerToolsRuntime.Close())
	}
	return controlErr
}

// ensureStarted provisions and supervises the process and waits for the
// initialize handshake exactly once. Subsequent calls return the cached result.
func (p *Provider) ensureStarted(req ai.Request) error {
	p.startOnce.Do(func() {
		if err := p.provisionAndSupervise(req); err != nil {
			p.setInitResult(err)
		}
		// On success, onChildStarted (or OnExit) calls setInitResult.
	})

	select {
	case <-p.initDone:
		return p.initErr
	case <-time.After(initTimeout):
		return fmt.Errorf("claude-agent: initialize handshake timed out after %s", initTimeout)
	}
}

func (p *Provider) provisionAndSupervise(req ai.Request) error {
	proc, err := newAgentProcess(p)
	if err != nil {
		return err
	}

	sup := proc.Supervise(exec.SuperviseOptions{
		RestartPolicy: exec.RestartNo,
		// One query() session stays alive for the whole run, so this process
		// outlives any wait its caller makes. Left as a foreground task it
		// deadlocks every global task drain issued mid-run — a commit hook
		// generating an AI message between turns is the reported case: the drain
		// blocks the work that would send `shutdown`, and the process keeps the
		// drain from returning. Only Close stops it.
		Task: p.taskIdentity(req),
		OnStarted: func(child *exec.Process) {
			p.procMu.Lock()
			p.proc = child
			p.procMu.Unlock()
			go p.onChildStarted(child, req)
		},
		OnExit: func() {
			p.procExitedOnce.Do(func() { close(p.procExited) })
			// If the process exited before the handshake completed, surface a
			// loud error instead of letting ensureStarted wait out its timeout.
			p.setInitResult(fmt.Errorf("%s", p.withProcessOutput("claude-agent: process exited before initialize completed")))
		},
	})
	p.sup = sup
	sup.Start()
	return nil
}

// onChildStarted binds a fresh jsonrpc.Client to the running child's stdio,
// starts the read loop, and performs the initialize handshake.
func (p *Provider) onChildStarted(child *exec.Process, req ai.Request) {
	stdin := child.Stdin()
	stdout := child.StdoutReader()
	if stdin == nil || stdout == nil {
		p.setInitResult(fmt.Errorf("claude-agent: child stdio pipes unavailable"))
		return
	}

	rpc := jsonrpc.New(jsonrpc.Options{Out: stdin, In: stdout, Handlers: jsonrpc.Handlers{
		OnNotification: p.onNotification,
		OnRequest:      p.onRequest,
	}})
	p.rpc = rpc
	go func() { _ = rpc.Run(p.baseCtx) }()

	ctx, cancel := context.WithTimeout(p.baseCtx, initCallTimeout)
	defer cancel()
	params, err := p.initializeParams(req)
	if err != nil {
		p.setInitResult(err)
		return
	}
	reply, err := rpc.Call(ctx, methodInitialize, params)
	if err != nil {
		p.setInitResult(fmt.Errorf("claude-agent: initialize failed: %w", err))
		return
	}
	p.setInitResult(checkBridgeProtocol(reply))
}

// initializeParams maps the first request + provider config onto the SDK
// Options the agent.ts initialize handler understands.
func (p *Provider) initializeParams(req ai.Request) (initializeParams, error) {
	// brokered means the caller wants to vet each tool over the can_use_tool
	// round-trip, so the SDK must consult canUseTool instead of auto-approving:
	// bypassPermissions / allowDangerouslySkipPermissions would skip it entirely.
	// The broker callback is a runtime concern, carried on the provider's Config.
	brokered := p.cfg.OnApproval != nil

	// The posture and the isolation boundary are independent: the mode comes from
	// permissions and applies whether or not a sandbox was requested.
	mode := "default"
	if requested := req.Permissions.Mode; requested != "" {
		if !api.PermissionCapabilitiesFor(api.RuntimeOf(api.Anthropic, api.ModeAgent)).ModeSupport(requested).Honoured() {
			return initializeParams{}, fmt.Errorf("permissions.mode %q is not supported by %s", requested, api.RuntimeOf(api.Anthropic, api.ModeAgent))
		}
		mode = string(requested)
	}
	var sandbox map[string]any
	if req.Sandbox != nil {
		translated, err := api.TranslateClaudeSandbox(api.RuntimeOf(api.Anthropic, api.ModeAgent), *req.Sandbox)
		if err != nil {
			return initializeParams{}, err
		}
		sandbox = translated
	}
	// AllowList/DenyList, not the raw Allow/Deny slices: an `off` tool mode is a
	// deny that only the normalized policy map reports, and forwarding the raw
	// slice would let `tools: {Bash: off}` run. The lists are built from the
	// tools as claude names them, so a portable `shell: deny` reaches Bash.
	permissions, ignored := req.Permissions.ForRuntime(api.Anthropic, api.ModeAgent)
	for _, warning := range ignored {
		log.Warnf("%s", warning)
	}
	tools := permissions.Tools
	allowed := tools.AllowList()
	if req.Permissions.HasPreset(api.PresetEdit) {
		if len(allowed) == 0 {
			allowed = safeEditAllowlist
		}
	}
	// An absent permissions block is "the caller declared no policy", never "the
	// caller granted everything" — so it resolves to the ask/deny default whether
	// or not a broker is attached. OnApproval is nil on every path but the chat
	// server, so the unbrokered branch is the common one: defaulting it to bypass
	// meant a prompt with no `permissions:` ran unconfined here while the same
	// prompt on claude-cli got the default posture.
	if brokered && mode == "bypassPermissions" {
		return initializeParams{}, fmt.Errorf("sandbox mode off cannot bypass Claude Agent built-in tools while preserving brokered MCP permissions")
	}

	approvalMode := "auto"
	disallowed := req.Permissions.Tools.ClaudeDenyList(tools)
	if brokered {
		approvalMode = "ask"
	} else {
		disallowed = append(disallowed, "AskUserQuestion")
	}

	resume := req.SessionID
	if resume == "" {
		resume = p.cfg.SessionID
	}

	// Prefer the per-request budget (like claude-cli, which reads req.Budget.Cost)
	// and fall back to the config default, so both Claude backends resolve the
	// ceiling from the same source (finding A4).
	maxBudget := req.Budget.Cost
	if maxBudget == 0 {
		maxBudget = p.cfg.Budget.Cost
	}
	env, err := api.ClaudeRequestTimeoutEnv(req.Budget)
	if err != nil {
		return initializeParams{}, err
	}

	return initializeParams{
		Cwd:          req.Cwd(),
		Model:        bridgeModel(p.GetModel()),
		Effort:       req.Effort,
		SystemPrompt: req.Prompt.System,
		AppendSystemPrompt: strings.Join([]string{req.Prompt.AppendSystem, ai.QuestionInstructions(ai.QuestionChannel{
			Native: "AskUserQuestion", NativeAvailable: brokered && tools["AskUserQuestion"] != api.ToolPolicyDeny, Tools: p.servedTools,
			CallerApprovalAvailable: p.cfg.CallerTools != nil || brokered,
		})}, "\n\n"),
		AllowedTools:       allowed,
		DisallowedTools:    disallowed,
		AdditionalDirs:     req.Permissions.CleanDirectories(),
		MaxTurns:           req.Budget.MaxTurns,
		MaxBudgetUsd:       maxBudget,
		PermissionMode:     mode,
		Sandbox:            sandbox,
		Resume:             resume,
		ApprovalMode:       approvalMode,
		OutputSchema:       p.sessionSchema,
		MonitorURL:         monitorHooksURL(req),
		MonitorEvents:      monitorHookEvents(req),
		MCPServers:         callerToolServers(p.callerTools),
		StrictMCPConfig:    req.Permissions.MCP.Disabled,
		CallerToolUseIDKey: callerToolUseIDKey(p.callerTools),
		GuardGitCommits:    req.Workflow != nil && len(req.Workflow.Commits) > 0,
		Env:                env,
	}, nil
}

// monitorHooksURL resolves the captain serve URL the SDK's session-monitoring
// hooks deliver lifecycle events to; empty disables injection (bare runs,
// CAPTAIN_MONITOR_HOOKS=off).
func monitorHooksURL(req ai.Request) string {
	if !api.MonitorHooksEnabled(req) {
		return ""
	}
	return hook.ServeURL()
}

// monitorHookEvents are the hook catalog's Claude events the SDK subscribes to
// alongside monitorHooksURL.
func monitorHookEvents(req ai.Request) []string {
	if !api.MonitorHooksEnabled(req) {
		return nil
	}
	return hook.ClaudeNotifyEvents()
}

func (p *Provider) setInitResult(err error) {
	p.initMu.Lock()
	defer p.initMu.Unlock()
	select {
	case <-p.initDone:
		return // already resolved
	default:
		p.initErr = err
		close(p.initDone)
	}
}
