package claudeagent

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/api"
)

// bridgeProtocolVersion is the agent.ts protocol this provider speaks. It must
// equal PROTOCOL_VERSION in protocol.ts; bump both when the bridge contract
// changes. Version 2 added can_use_tool interrupt and the elicit request.
// Version 3 added session/state, which ends a turn, and parent_tool_use_id on
// subagent tool notifications. Version 4 made the git add/commit guard
// conditional on initialize's guardGitCommits. Version 5 stamps each prompt's
// uuid and reports the prompts a result consumed (user_message_uuids).
// Version 6 starts Claude Code with initialize's env on top of the bridge's.
const bridgeProtocolVersion = 6

// initializeReply is agent.ts's answer to initialize.
type initializeReply struct {
	OK              bool `json:"ok"`
	ProtocolVersion int  `json:"protocolVersion"`
}

// checkBridgeProtocol refuses a bridge older than this provider, such as a
// stale agent.ts left running across an upgrade, which would silently drop
// the fields and requests it does not know.
func checkBridgeProtocol(raw json.RawMessage) error {
	var reply initializeReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return fmt.Errorf("claude-agent: unreadable initialize reply %s: %w", raw, err)
	}
	if reply.ProtocolVersion < bridgeProtocolVersion {
		return fmt.Errorf("claude-agent: the agent.ts bridge speaks protocol %d but captain needs bridge protocol %d; restart captain so it reinstalls the embedded bridge", reply.ProtocolVersion, bridgeProtocolVersion)
	}
	return nil
}

type initializeParams struct {
	Cwd                string     `json:"cwd,omitempty"`
	Model              string     `json:"model,omitempty"`
	Effort             api.Effort `json:"effort,omitempty"`
	SystemPrompt       string     `json:"systemPrompt,omitempty"`
	AppendSystemPrompt string     `json:"appendSystemPrompt,omitempty"`
	AllowedTools       []string   `json:"allowedTools,omitempty"`
	DisallowedTools    []string   `json:"disallowedTools,omitempty"`
	// AdditionalDirs are paths outside Cwd the SDK's own tools may reach. Without
	// them a run in a worktree raises a permission request for every read of its
	// parent checkout, and a headless run has nobody to answer one.
	AdditionalDirs []string        `json:"additionalDirectories,omitempty"`
	MaxTurns       int             `json:"maxTurns,omitempty"`
	MaxBudgetUsd   float64         `json:"maxBudgetUsd,omitempty"`
	PermissionMode string          `json:"permissionMode,omitempty"`
	Sandbox        map[string]any  `json:"sandbox,omitempty"`
	Resume         string          `json:"resume,omitempty"`
	ApprovalMode   string          `json:"approvalMode,omitempty"`
	OutputSchema   json.RawMessage `json:"outputSchema,omitempty"`
	MonitorURL     string          `json:"monitorUrl,omitempty"`
	// MonitorEvents are the hook catalog's Claude events, set with MonitorURL.
	MonitorEvents      []string                    `json:"monitorEvents,omitempty"`
	MCPServers         map[string]callerToolServer `json:"mcpServers,omitempty"`
	CallerToolUseIDKey string                      `json:"callerToolUseIDKey,omitempty"`
	// StrictMCPConfig limits the SDK to MCPServers. Without it every ambient
	// server (.mcp.json, user settings, plugins) loads alongside them.
	StrictMCPConfig bool `json:"strictMcpConfig,omitempty"`
	// GuardGitCommits blocks the agent's own `git add`/`git commit`. It is set
	// only when the run's commits are owned — workflow.commits is declared, which
	// is also the declaration a host owning commits (promptrun CallerOwnsCommits)
	// keeps on the request. Otherwise git falls through to the permission rules.
	GuardGitCommits bool `json:"guardGitCommits"`
	// Env holds variables Claude Code starts with on top of the bridge's own
	// environment: API_TIMEOUT_MS from budget.requestTimeout.
	Env map[string]string `json:"env,omitempty"`
}
