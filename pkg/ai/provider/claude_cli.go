package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/callertools"
	"github.com/flanksource/captain/pkg/ai/observation"
	"github.com/flanksource/captain/pkg/ai/provider/clauderouter"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/claude"
)

var claudeCLICommand = "claude"

type ClaudeCLI struct {
	model   string
	sandbox *api.SandboxConfig
	cfg     ai.Config
	route   *clauderouter.Config
}

func NewClaudeCLI(cfg ai.Config) *ClaudeCLI {
	model := cfg.Model.Name
	if strings.TrimSpace(model) == "" {
		model = "opus"
	}
	return &ClaudeCLI{model: model, sandbox: cfg.ResolvedSandbox(), cfg: cfg}
}

func (c *ClaudeCLI) GetModel() string { return c.model }
func (c *ClaudeCLI) GetRuntime() ai.Runtime {
	if c.route != nil {
		return ai.RuntimeOf(c.cfg.Model.Provider, ai.ModeCLI)
	}
	return ai.RuntimeOf(ai.Anthropic, ai.ModeCLI)
}
func (c *ClaudeCLI) SupportsCallerTools() bool { return true }

var _ api.ToolCapableProvider = (*ClaudeCLI)(nil)

func (c *ClaudeCLI) Execute(ctx context.Context, req ai.Request) (*ai.Response, error) {
	start := time.Now()
	events, err := c.ExecuteStream(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := CoalesceStreamForRuntime(ctx, c.GetRuntime(), c.model, events, start)
	if err != nil {
		return nil, err
	}
	if req.Prompt.Schema != nil {
		raw, _ := resp.StructuredData.(json.RawMessage)
		if len(raw) == 0 {
			raw = json.RawMessage(resp.Text)
		}
		if err := ai.BindStructuredOutput(req.Prompt.Schema, raw); err != nil {
			return nil, err
		}
		resp.StructuredData = req.Prompt.Schema
		resp.Text = ""
	}
	return resp, nil
}

func (c *ClaudeCLI) ExecuteStream(ctx context.Context, req ai.Request) (<-chan ai.Event, error) {
	capture := observation.RuntimeCaptureFromContext(ctx)
	callerTools, err := callertools.StartCLI(ctx, c.cfg, req)
	if err != nil {
		return nil, fmt.Errorf("claude-cli: %w", err)
	}
	args, removeArgFiles, err := buildClaudeCLIArgsWithMCP(c.model, req, capture.MCPConfigs, callerTools)
	var router *clauderouter.Server
	cleanup := func() {
		if router != nil {
			if err := router.Close(); err != nil {
				log.Warnf("close Claude router: %v", err)
			}
		}
		removeArgFiles()
		if err := callerTools.Close(); err != nil {
			log.Warnf("claude-cli: close caller tools: %v", err)
		}
	}
	if err != nil {
		cleanup()
		return nil, err
	}
	var env []func([]string) []string
	if c.route != nil {
		cfg := *c.route
		if req.Effort != "" {
			cfg.Effort = string(req.Effort)
		}
		router, err = clauderouter.Start(ctx, cfg)
		if err != nil {
			cleanup()
			return nil, err
		}
		env = append(env, router.Environment)
	}
	cmd, stdout, stderrBuf, closeSandbox, err := startCLIStream(ctx, claudeCLICommand, args, []byte(composePrompt(req)), &req, c.sandbox, env...)
	if err != nil {
		cleanup()
		return nil, err
	}
	out := make(chan ai.Event, 16)
	go func() {
		defer close(out)
		defer cleanup()
		defer closeSandbox()
		defer func() { _ = stdout.Close() }()
		iterator := claude.NewStreamJSONIterator(stdout)
		for iterator.Next() {
			for _, ev := range claudeEntryEvents(iterator.Entry(), c.model) {
				if c.route != nil {
					ev.Model = c.model
					if ev.Kind == ai.EventResult && ev.Usage != nil {
						ev.CostUSD = ai.PriceUsage(c.cfg.Model.Provider, c.model, *ev.Usage, 0).Total()
						ev.Input["total_cost_usd"] = ev.CostUSD
					}
				}
				emit(ctx, out, ev)
			}
		}
		if err := iterator.Err(); err != nil {
			emit(ctx, out, ai.Event{Kind: ai.EventError, Error: fmt.Sprintf("claude stream-json: %v", err), Model: c.model})
		}
		if err := finishCLIStream(ctx, cmd, stderrBuf); err != nil {
			emit(ctx, out, ai.Event{Kind: ai.EventError, Error: err.Error(), Model: c.model})
		}
	}()
	return out, nil
}

func buildClaudeCLIArgs(model string, req ai.Request) ([]string, func(), error) {
	return buildClaudeCLIArgsWithMCP(model, req, nil, nil)
}

// buildClaudeCLIArgsWithMCP renders argv. callerTools, when non-nil, is the
// caller-tool server the process connects to: its config file joins
// --mcp-config and its tools are pre-approved, since ask tools are gated by
// the server's own approval broker.
func buildClaudeCLIArgsWithMCP(model string, req ai.Request, mcpConfigs []string, callerTools *callertools.CLIRun) ([]string, func(), error) {
	args := []string{"-p", "--verbose", "--output-format", "stream-json"}
	cleanup := func() {}
	// claude-cli advertises tool-policy support, but only for allow/deny: the
	// guard still has to reject the policies no transport can express.
	if err := api.RequireToolPolicySupport(api.Anthropic, api.ModeCLI, req.Permissions); err != nil {
		return nil, cleanup, err
	}
	if err := validatePermissionMode(api.RuntimeOf(api.Anthropic, api.ModeCLI), req.Permissions.Mode); err != nil {
		return nil, cleanup, err
	}
	if m := claudeCLIModel(model); m != "" {
		args = append(args, "--model", m)
	}
	if req.Prompt.System != "" {
		args = append(args, "--system-prompt", req.Prompt.System)
	}
	if req.Prompt.AppendSystem != "" {
		args = append(args, "--append-system-prompt", req.Prompt.AppendSystem)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	}
	if req.Effort != "" {
		args = append(args, "--effort", string(req.Effort))
	}
	if req.Budget.Cost > 0 {
		args = append(args, "--max-budget-usd", fmt.Sprintf("%g", req.Budget.Cost))
	}
	if mode := cliClaudePermissionMode(permissionMode(req)); mode != "" {
		args = append(args, "--permission-mode", mode)
	}
	permissions, ignored := req.Permissions.ForRuntime(api.Anthropic, api.ModeCLI)
	for _, warning := range ignored {
		log.Warnf("%s", warning)
	}
	tools := permissions.Tools
	allow := tools.AllowList()
	if callerTools != nil {
		allow = append(allow, callerTools.ClaudeAllowedTools()...)
	}
	if len(allow) > 0 {
		args = append(args, "--allowedTools", strings.Join(allow, ","))
	}
	if deny := req.Permissions.Tools.ClaudeDenyList(tools); len(deny) > 0 {
		args = append(args, "--disallowedTools", strings.Join(deny, ","))
	}
	if dirs := req.Permissions.CleanDirectories(); len(dirs) > 0 {
		args = append(append(args, "--add-dir"), dirs...)
	}
	for _, dir := range req.Memory.Skills {
		if strings.TrimSpace(dir) != "" {
			args = append(args, "--plugin-dir", dir)
		}
	}
	if req.Memory.SkipSkills {
		args = append(args, "--disable-slash-commands")
	}
	if req.Memory.Bare || req.Permissions.HasPreset(api.PresetBare) {
		args = append(args, "--bare")
	}
	if req.Permissions.MCP.Disabled && len(mcpConfigs) > 0 {
		return nil, cleanup, fmt.Errorf("claude-cli: explicit MCP configs conflict with disabled MCP")
	}
	configs := slices.Clone(mcpConfigs)
	if callerTools != nil {
		path, err := callerTools.ClaudeMCPConfigFile()
		if err != nil {
			return nil, cleanup, fmt.Errorf("claude-cli: %w", err)
		}
		configs = append(configs, path)
	}
	// Explicit configs and mcp.disabled are strict; captain's own caller-tool
	// server alone joins the ambient servers.
	strict := len(mcpConfigs) > 0 || req.Permissions.MCP.Disabled
	switch {
	case len(configs) > 0:
		args = append(append(args, "--mcp-config"), configs...)
	case strict:
		args = append(args, "--mcp-config", `{"mcpServers":{}}`)
	}
	if strict {
		args = append(args, "--strict-mcp-config")
	}
	monitorBinary := ""
	if binary, ok := hookBinary(); ok && api.MonitorHooksEnabled(req) {
		monitorBinary = binary
	}
	settings, err := claudeSettingsDocument(req, monitorBinary)
	if err != nil {
		return nil, cleanup, err
	}
	if len(settings) > 0 {
		settingsPath, remove, err := writeClaudeSettings(settings)
		if err != nil {
			return nil, cleanup, err
		}
		cleanup = remove
		args = append(args, "--settings", settingsPath)
	}
	schema, err := ai.SchemaJSONForRuntime(ai.Anthropic, ai.ModeCLI, req.Prompt)
	if err != nil {
		return nil, cleanup, fmt.Errorf("claude-cli: cannot derive structured-output schema: %w", err)
	}
	if len(schema) > 0 {
		args = append(args, "--json-schema", string(schema))
	}
	return args, cleanup, nil
}

// claudeCLIModel renders the --model argument. The id arrives resolved, so this
// only drops the bare agent sentinel, which names a family rather than a model
// and lets the CLI use its own default.
func claudeCLIModel(model string) string {
	model = strings.TrimSpace(model)
	if model == "claude" {
		return ""
	}
	return model
}

func cliClaudePermissionMode(mode api.PermissionMode) string {
	switch mode {
	case "", api.PermissionDefault:
		return ""
	case api.PermissionAuto:
		return "auto"
	case api.PermissionAcceptEdits:
		return "acceptEdits"
	case api.PermissionBypass:
		return "bypassPermissions"
	case api.PermissionDontAsk:
		return "dontAsk"
	case api.PermissionPlan:
		return "plan"
	default:
		return string(mode)
	}
}

func claudeEntryEvents(entry claude.HistoryEntry, fallbackModel string) []ai.Event {
	model := firstNonEmpty(entry.Message.Model, fallbackModel)
	var out []ai.Event
	for _, block := range entry.Message.Content {
		switch block.Type {
		case claude.ContentTypeText:
			if block.Text != "" && entry.Message.Role == claude.MessageRoleAssistant {
				out = append(out, ai.Event{Kind: ai.EventText, Text: block.Text, SessionID: entry.SessionID, Model: model})
			}
		case claude.ContentTypeThinking:
			if block.Thinking != "" {
				out = append(out, ai.Event{Kind: ai.EventThinking, Text: block.Thinking, SessionID: entry.SessionID, Model: model})
			}
		case claude.ContentTypeToolUse:
			input := map[string]any{}
			if len(block.Input) > 0 {
				_ = json.Unmarshal(block.Input, &input)
			}
			ev := ai.Event{Kind: ai.EventToolUse, Tool: block.Name, Input: input, ToolCallID: block.ID, SessionID: entry.SessionID, Model: model, Raw: entry}
			switch block.Name {
			case "SessionInit":
				ev.Kind = ai.EventSystem
				ev.Tool = "SessionInit"
				if session, _ := input["session_id"].(string); session != "" {
					ev.SessionID = session
				}
			case "Result":
				ev = claudeResultEvent(entry, block, input, model)
			case "ApiError":
				ev.Kind = ai.EventError
				ev.Error = firstString(input, "error", "message", "result")
				ev.Raw = entry
			}
			out = append(out, ev)
		case claude.ContentTypeToolResult:
			ev := ai.Event{Kind: ai.EventToolResult, Text: string(block.Content), ToolCallID: block.ToolUseID, Success: !block.IsError, SessionID: entry.SessionID, Model: model, Raw: entry}
			out = append(out, ev)
		}
	}
	return out
}

func claudeResultEvent(entry claude.HistoryEntry, block claude.ContentBlock, input map[string]any, model string) ai.Event {
	ev := ai.Event{
		Kind:      ai.EventResult,
		Tool:      "Result",
		Success:   !truthy(input["is_error"]),
		SessionID: entry.SessionID,
		Model:     model,
		Input:     input,
		Raw:       entry,
	}
	if result, _ := input["result"].(string); result != "" {
		ev.Text = result
	}
	if ev.SessionID == "" {
		if session, _ := input["session_id"].(string); session != "" {
			ev.SessionID = session
		}
	}
	if ev.SessionID != "" && input != nil {
		input["session_id"] = ev.SessionID
	}
	if errText := firstString(input, "error", "result"); !ev.Success && errText != "" {
		ev.Error = errText
	}
	if cost, ok := number(input["total_cost_usd"]); ok {
		ev.CostUSD = cost
	}
	ev.Usage = claudeResultUsage(entry, input)
	if len(block.Input) > 0 {
		ev.StructuredData = structuredJSONFromResult(input)
	}
	return ev
}

// claudeResultUsage reads a result event's token counts. A stream-json `result`
// line reports the turn's totals at the top level, so the synthetic entry built
// for it carries no message-level usage; the flattened input map is the source
// of truth there, and Message.Usage only for a real assistant message.
func claudeResultUsage(entry claude.HistoryEntry, input map[string]any) *ai.Usage {
	usage := entry.Message.Usage
	if usage == nil {
		raw, ok := input["usage"]
		if !ok {
			return nil
		}
		encoded, err := json.Marshal(raw)
		if err != nil {
			return nil
		}
		var decoded claude.Usage
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			return nil
		}
		usage = &decoded
	}
	return &ai.Usage{
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  usage.CacheReadInputTokens,
		CacheWriteTokens: usage.CacheCreationInputTokens,
	}
}

func structuredJSONFromResult(input map[string]any) json.RawMessage {
	result, _ := input["result"].(string)
	if strings.TrimSpace(result) == "" {
		return nil
	}
	var js json.RawMessage
	if json.Unmarshal([]byte(result), &js) == nil {
		return js
	}
	return nil
}

func firstString(input map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := input[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true"
	default:
		return false
	}
}

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
