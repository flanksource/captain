package claudeagent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/flanksource/clicky/exec"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
)

const (
	fakeServerEnv = "CLAUDEAGENT_FAKE_SERVER"
	fakeModeEnv   = "CLAUDEAGENT_FAKE_MODE"
	fakeMarkerEnv = "CLAUDEAGENT_FAKE_MARKER"
)

type fakeCallerToolServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type fakeInitializeParams struct {
	OutputSchema       json.RawMessage                 `json:"outputSchema"`
	MCPServers         map[string]fakeCallerToolServer `json:"mcpServers"`
	CallerToolUseIDKey string                          `json:"callerToolUseIDKey"`
}

func TestMain(m *testing.M) {
	if os.Getenv(fakeServerEnv) == "1" {
		runFakeServer()
		os.Exit(0)
	}
	os.Exit(runIsolated(m))
}

// runIsolated runs the tests with the session state directory, where a bound
// session records its control socket, in a short throwaway directory: the
// user's own cache stays untouched, and the test runner's temp dir is too long
// for a unix socket address.
func runIsolated(m *testing.M) int {
	cache, err := os.MkdirTemp("/tmp", "cagent")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(cache)
	if err := os.Setenv("XDG_CACHE_HOME", cache); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func runFakeServer() {
	mode := os.Getenv(fakeModeEnv)
	marker := os.Getenv(fakeMarkerEnv)
	var initialization fakeInitializeParams
	initHadSchema := false
	promptCount := 0

	enc := func(obj map[string]any) {
		encoded, _ := json.Marshal(obj)
		_, _ = os.Stdout.Write(append(encoded, '\n'))
	}
	id := func(raw json.RawMessage) any {
		if len(raw) == 0 {
			return nil
		}
		return raw
	}
	results := &fakeResults{enc: enc}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &frame) != nil {
			continue
		}
		if frame.Method == "" && len(frame.Result) > 0 {
			results.completed("decision=" + string(frame.Result))
			continue
		}
		switch frame.Method {
		case "initialize":
			_ = json.Unmarshal(frame.Params, &initialization)
			initHadSchema = len(initialization.OutputSchema) > 0
			enc(map[string]any{"jsonrpc": "2.0", "id": id(frame.ID), "result": fakeInitializeReply(mode)})
		case "prompt":
			promptCount++
			var prompt struct {
				UUID string `json:"uuid"`
			}
			_ = json.Unmarshal(frame.Params, &prompt)
			results.unconsumed = append(results.unconsumed, prompt.UUID)
			enc(map[string]any{"jsonrpc": "2.0", "id": id(frame.ID), "result": map[string]any{"accepted": true}})
			// Like the SDK's system/init, the session announces itself inside the
			// first query, never between initialize and the first prompt.
			if promptCount == 1 {
				enc(map[string]any{"jsonrpc": "2.0", "method": "session/init", "params": map[string]any{
					"session_id": "fake-sess", "model": "claude-sonnet-4-5", "tools": []string{"Read", "Bash"},
				}})
			}
			enc(map[string]any{"jsonrpc": "2.0", "method": "message/text", "params": map[string]any{"text": "hi from fake"}})
			runFakeTurn(mode, promptCount, initHadSchema, initialization, enc, results)
		case "interrupt":
			if marker != "" {
				_ = os.WriteFile(marker, []byte("interrupted"), 0o644)
			}
			enc(map[string]any{"jsonrpc": "2.0", "id": id(frame.ID), "result": map[string]any{}})
		case "set_permission_mode", "set_model":
			var params struct {
				Mode  string `json:"mode"`
				Model string `json:"model"`
			}
			_ = json.Unmarshal(frame.Params, &params)
			if marker != "" {
				_ = os.WriteFile(marker, []byte(frame.Method+" "+params.Mode+params.Model), 0o644)
			}
			enc(map[string]any{"jsonrpc": "2.0", "id": id(frame.ID), "result": map[string]any{}})
		case "shutdown":
			enc(map[string]any{"jsonrpc": "2.0", "id": id(frame.ID), "result": map[string]any{}})
			os.Exit(0)
		}
	}
}

const (
	fakeModeUnversionedBridge = "bridge-unversioned"
	fakeModeOldBridge         = "bridge-old"
)

func fakeInitializeReply(mode string) map[string]any {
	switch mode {
	case fakeModeUnversionedBridge:
		return map[string]any{"ok": true}
	case fakeModeOldBridge:
		return map[string]any{"ok": true, "protocolVersion": bridgeProtocolVersion - 1}
	}
	return map[string]any{"ok": true, "protocolVersion": bridgeProtocolVersion}
}

func runFakeTurn(
	mode string,
	promptCount int,
	initHadSchema bool,
	initialization fakeInitializeParams,
	enc func(map[string]any),
	results *fakeResults,
) {
	switch mode {
	case "error-output":
		_, _ = os.Stderr.WriteString("claude subprocess authentication detail\n")
		enc(map[string]any{"jsonrpc": "2.0", "method": "turn/error", "params": map[string]any{
			"message": "Claude Code process exited with code 1",
		}})
	case "steer":
		// The steered prompt reached the CLI as it went idle, so it runs as a
		// turn of its own after an idle that must not end the captain turn.
		if promptCount == 2 {
			results.result("first prompt complete", results.take(1))
			results.idle()
			results.completed("steered prompt complete")
		}
	case "steer-folded":
		// Prompts steered into the running turn fold into its single result.
		if promptCount == 3 {
			results.completed("folded prompts complete")
		}
	case "approval":
		enc(map[string]any{"jsonrpc": "2.0", "id": "perm-1", "method": "can_use_tool", "params": map[string]any{
			"tool": "Bash", "input": map[string]any{"command": "ls"}, "tool_use_id": "tu1",
		}})
	case "plan-approval":
		enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_use", "params": map[string]any{
			"tool": "ExitPlanMode", "id": "tu-plan",
			"input": map[string]any{"plan": "1. change the seam", "planFilePath": "/repo/.claude/plans/x.md"},
		}})
		enc(map[string]any{"jsonrpc": "2.0", "id": "perm-plan", "method": "can_use_tool", "params": map[string]any{
			"tool": "ExitPlanMode", "tool_use_id": "tu-plan",
			"input": map[string]any{"plan": "1. change the seam", "planFilePath": "/repo/.claude/plans/x.md"},
		}})
	case "hang":
	case "structured":
		enc(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
			"success": true, "session_id": "fake-sess", "cost_usd": 0.01, "subtype": "success",
			"usage":              map[string]any{"input_tokens": 10, "output_tokens": 5},
			"user_message_uuids": results.take(len(results.unconsumed)),
			"structured_output": map[string]any{
				"company_name": "Anthropic", "founded_year": 2021, "received_schema": initHadSchema,
			},
		}})
		enc(fakeSessionState("idle"))
	case "background":
		runFakeBackgroundAgent(enc, results)
	case "caller-tools":
		if err := runFakeCallerTool(initialization, enc, results); err != nil {
			enc(map[string]any{"jsonrpc": "2.0", "method": "turn/error", "params": map[string]any{"message": err.Error()}})
		}
	default:
		enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_use", "params": map[string]any{
			"tool": "Read", "id": "t1", "input": map[string]any{"file_path": "/x"},
		}})
		results.completed("hi from fake")
	}
}

func fakeSessionState(state string) map[string]any {
	return map[string]any{"jsonrpc": "2.0", "method": "session/state", "params": map[string]any{"state": state}}
}

// fakeResults settles prompts the way the SDK does: each result lists the
// uuids of the prompts it consumed (user_message_uuids), so prompts that arrive
// while a turn runs fold into that turn's one result.
type fakeResults struct {
	enc        func(map[string]any)
	unconsumed []string
}

func (r *fakeResults) take(n int) []string {
	taken := append([]string{}, r.unconsumed[:n]...)
	r.unconsumed = r.unconsumed[n:]
	return taken
}

func (r *fakeResults) result(text string, consumed []string) {
	r.enc(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
		"success": true, "session_id": "fake-sess", "cost_usd": 0.01,
		"result_text": text, "user_message_uuids": consumed,
		"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
	}})
}

func (r *fakeResults) idle() { r.enc(fakeSessionState("idle")) }

// completed settles every unconsumed prompt and, like the CLI, idles.
func (r *fakeResults) completed(text string) {
	r.result(text, r.take(len(r.unconsumed)))
	r.idle()
}

// runFakeBackgroundAgent replays the CLI's async Agent sequence: the Agent call
// returns at once, the main turn settles while the subagent still works, and
// the subagent's completion wakes a follow-up turn, which consumes no prompt,
// before the session idles.
func runFakeBackgroundAgent(enc func(map[string]any), results *fakeResults) {
	result := func(cost float64, consumed []string) {
		enc(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{
			"success": true, "session_id": "fake-sess", "cost_usd": cost, "user_message_uuids": consumed,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		}})
	}
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_use", "params": map[string]any{
		"tool": "Agent", "id": "agent-1", "input": map[string]any{"run_in_background": true},
	}})
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_result", "params": map[string]any{
		"id": "agent-1", "content": "Async agent launched successfully.",
	}})
	result(0.01, results.take(len(results.unconsumed)))
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_use", "params": map[string]any{
		"tool": "Bash", "id": "sub-1", "input": map[string]any{"command": "ls"}, "parent_tool_use_id": "agent-1",
	}})
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_result", "params": map[string]any{
		"id": "sub-1", "content": "ok", "parent_tool_use_id": "agent-1",
	}})
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/text", "params": map[string]any{"text": "subagent reported"}})
	result(0.03, nil)
	enc(fakeSessionState("idle"))
}

func runFakeCallerTool(
	initialization fakeInitializeParams,
	enc func(map[string]any),
	results *fakeResults,
) error {
	server, ok := initialization.MCPServers["captain"]
	if !ok || initialization.CallerToolUseIDKey == "" {
		return fmt.Errorf("fake caller tools were not initialized")
	}
	const toolUseID = "claude-tool-use-1"
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_use", "params": map[string]any{
		"tool": "invoice_get", "id": toolUseID, "input": map[string]any{"id": "inv-1"},
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	channel, err := transport.NewStreamableHTTP(server.URL, transport.WithHTTPHeaders(server.Headers))
	if err != nil {
		return err
	}
	client := mcpclient.NewClient(channel)
	if err := client.Start(ctx); err != nil {
		return err
	}
	defer client.Close()
	request := mcp.InitializeRequest{}
	request.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	request.Params.ClientInfo = mcp.Implementation{Name: "claude-agent-fake", Version: "1.0.0"}
	if _, err := client.Initialize(ctx, request); err != nil {
		return err
	}
	call := mcp.CallToolRequest{}
	call.Params.Name = "invoice_get"
	call.Params.Arguments = map[string]any{
		"id": "inv-1", initialization.CallerToolUseIDKey: toolUseID,
	}
	result, err := client.CallTool(ctx, call)
	if err != nil {
		return err
	}
	content, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return err
	}
	enc(map[string]any{"jsonrpc": "2.0", "method": "message/tool_result", "params": map[string]any{
		"id": toolUseID, "content": string(content), "is_error": result.IsError,
	}})
	results.completed("caller tool complete")
	return nil
}

// fakeAgentT is satisfied by both *testing.T and GinkgoT().
type fakeAgentT interface {
	require.TestingT
	Helper()
	Cleanup(func())
}

func withFakeAgentProcess(t fakeAgentT) {
	t.Helper()
	withFakeAgentProcessEnv(t, map[string]string{fakeServerEnv: "1"})
}

func withFakeAgentProcessEnv(t fakeAgentT, env map[string]string) {
	t.Helper()
	self, err := os.Executable()
	require.NoError(t, err)
	original := newAgentProcess
	newAgentProcess = func(*Provider) (*exec.Process, error) {
		return exec.NewExec(self).WithStdioPipe().WithEnv(env), nil
	}
	t.Cleanup(func() { newAgentProcess = original })
}
