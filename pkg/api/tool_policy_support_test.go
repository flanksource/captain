package api

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRequireToolPolicySupport enumerates which runtimes may carry a per-tool
// policy. A deny-list exists only to forbid a tool, so a runtime that drops it
// runs with strictly more authority than the spec granted — the run must fail
// instead. The table is the contract: adding a provider×mode cell forces a
// decision here.
//
// The API modes ship no built-in tools, so a deny naming one (`Bash`) is ignored
// there rather than refused; the agent runtimes that cannot filter must refuse
// it under their own name for the tool.
func TestRequireToolPolicySupport(t *testing.T) {
	supported := map[Runtime]bool{
		{Provider: "anthropic", Mode: ModeCLI}:   true,
		{Provider: "subq", Mode: ModeCLI}:        true,
		{Provider: "anthropic", Mode: ModeAgent}: true,
		{Provider: "anthropic", Mode: ModeCmux}:  true,
	}
	translated := map[string]string{"openai": "shell (from Bash)", "google": "run_shell_command (from Bash)"}

	policy := Permissions{Tools: Tools{"Bash": ToolPolicyDeny}}
	for _, runtime := range AllRuntimes() {
		t.Run(runtime.String(), func(t *testing.T) {
			p, ok := runtime.ModelProvider()
			if !ok {
				t.Fatalf("AllRuntimes returned %s, which resolves to no provider", runtime)
			}
			err := RequireToolPolicySupport(p, runtime.Mode, policy)
			if supported[runtime] || runtime.Mode == ModeAPI {
				if err != nil {
					t.Fatalf("%s must carry or ignore a built-in tool policy, got %v", runtime, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s silently drops the deny-list; want a loud refusal", runtime)
			}
			// The message has to name the offending tools and a way forward, or the
			// operator cannot tell which knob to remove.
			for _, want := range []string{runtime.String(), translated[runtime.Provider], RuntimeOf(Anthropic, ModeCLI).String()} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

// TestRequireToolPolicySupport_EmptyPolicyAlwaysPasses keeps the guard scoped to
// runs that actually declared a policy: every runtime must stay usable without one.
func TestRequireToolPolicySupport_EmptyPolicyAlwaysPasses(t *testing.T) {
	for _, runtime := range AllRuntimes() {
		p, ok := runtime.ModelProvider()
		if !ok {
			t.Fatalf("AllRuntimes returned %s, which resolves to no provider", runtime)
		}
		if err := RequireToolPolicySupport(p, runtime.Mode, Permissions{}); err != nil {
			t.Errorf("%s rejected an empty policy: %v", runtime, err)
		}
	}
}

// legacyTools decodes the deprecated {allow, deny, modes} object, which is the
// only way "on"/"off" enter the policy map now that Tools is the map itself.
func legacyTools(t *testing.T, body string) Tools {
	t.Helper()
	var tools Tools
	if err := json.Unmarshal([]byte(body), &tools); err != nil {
		t.Fatalf("decode legacy tools %s: %v", body, err)
	}
	return tools
}

// TestRequireToolPolicySupport_NormalizesToolModes pins that the guard reads the
// canonical policy map: legacy `modes: {Bash: off}` decodes to a deny, so a
// backend with no tool filter must refuse it exactly like an explicit deny.
func TestRequireToolPolicySupport_NormalizesToolModes(t *testing.T) {
	policy := Permissions{Tools: legacyTools(t, `{"modes":{"Bash":"off"}}`)}
	err := RequireToolPolicySupport(OpenAI, ModeCLI, policy)
	if err == nil {
		t.Fatal("codex-cli silently drops an off tool mode; want a loud refusal")
	}
	if !strings.Contains(err.Error(), "Bash") {
		t.Errorf("error %q does not name the offending tool", err)
	}
	if err := RequireToolPolicySupport(Anthropic, ModeCLI, policy); err != nil {
		t.Fatalf("claude-cli must carry an off tool mode, got %v", err)
	}
	// Legacy `on` resolves to auto in this encoding — the allow list already
	// carries allow — and auto constrains nothing, so it needs no backend support.
	auto := Permissions{Tools: legacyTools(t, `{"modes":{"Read":"on"}}`)}
	if auto.Tools["Read"] != ToolPolicyAuto {
		t.Fatalf(`legacy modes "on" = %q, want auto`, auto.Tools["Read"])
	}
	if err := RequireToolPolicySupport(OpenAI, ModeCLI, auto); err != nil {
		t.Errorf("an auto policy constrains nothing but was refused: %v", err)
	}
}

// TestRequireToolPolicySupport_AskIsRefusedEverywhere pins the gap the tool
// policy cannot express: no transport has a per-tool prompt, so an `ask` would
// resolve to "allowed" even on the runtimes that advertise support.
func TestRequireToolPolicySupport_AskIsRefusedEverywhere(t *testing.T) {
	policy := Permissions{Tools: Tools{"Bash": ToolPolicyAsk}}
	for _, runtime := range AllRuntimes() {
		p, ok := runtime.ModelProvider()
		if !ok {
			t.Fatalf("AllRuntimes returned %s, which resolves to no provider", runtime)
		}
		err := RequireToolPolicySupport(p, runtime.Mode, policy)
		if err == nil {
			t.Errorf("%s accepted an unenforceable ask policy", runtime)
			continue
		}
		if !strings.Contains(err.Error(), "Bash") {
			t.Errorf("%s: error %q does not name the offending tool", runtime, err)
		}
	}
}

// TestToolsAllowDenyLists pins the projection every claude transport reads,
// exercised through the legacy shape because that is where the two spellings of
// a deny meet: an explicit `deny` list and a `modes: off` entry must both land
// in DenyList, and a `modes: on` entry must land in neither — it means auto here.
func TestToolsAllowDenyLists(t *testing.T) {
	tools := legacyTools(t, `{"allow":["Read"],"deny":["WebFetch"],"modes":{"Bash":"off","Glob":"on"}}`)
	if got := tools.DenyList(); len(got) != 2 || got[0] != "Bash" || got[1] != "WebFetch" {
		t.Errorf("DenyList() = %v, want [Bash WebFetch]", got)
	}
	if got := tools.AllowList(); len(got) != 1 || got[0] != "Read" {
		t.Errorf("AllowList() = %v, want [Read]", got)
	}
	if tools["Glob"] != ToolPolicyAuto {
		t.Errorf(`Glob = %q, want auto — legacy "on" is not allow in this encoding`, tools["Glob"])
	}
}

// TestRequireToolPolicySupport_AllowListToo pins that an allow-list is refused on
// the same backends: where there is no tool filter, an allowlist is equally
// unenforced, and silently ignoring it grants more than the spec allowed.
func TestRequireToolPolicySupport_AllowListToo(t *testing.T) {
	codexPolicy := Permissions{Tools: Tools{"exec_command": ToolPolicyAllow}}
	err := RequireToolPolicySupport(OpenAI, ModeCLI, codexPolicy)
	if err == nil {
		t.Fatal("codex-cli silently drops an allow-list; want a loud refusal")
	}
	if !strings.Contains(err.Error(), "exec_command") {
		t.Errorf("error %q does not name the offending tool", err)
	}
	claudePolicy := Permissions{Tools: Tools{"Read": ToolPolicyAllow}}
	if err := RequireToolPolicySupport(Anthropic, ModeCLI, claudePolicy); err != nil {
		t.Fatalf("claude-cli must carry an allow-list, got %v", err)
	}
}

// TestRequireToolPolicySupport_ForeignAllowIsInert pins the one relaxation of the
// guard: an allow naming another agent's built-in constrains nothing on a runtime
// that has no such tool, so a portable Claude-style allowlist (issue #110) must
// not abort a codex run. An allow written as a shared alias (`shell`, `Shell`)
// is portable in the same way, even where the alias is also one of the
// runtime's tool names. The check is per entry, so a mixed map keeps failing on
// the non-alias entries the runtime does own.
func TestRequireToolPolicySupport_ForeignAllowIsInert(t *testing.T) {
	claudeAllow := Tools{"shell": ToolPolicyAllow, "Shell": ToolPolicyAllow}
	for _, tool := range []string{"Bash", "Edit", "Glob", "Grep", "Read", "Write"} {
		claudeAllow[tool] = ToolPolicyAllow
	}
	for _, runtime := range []Runtime{RuntimeOf(OpenAI, ModeAgent), RuntimeOf(OpenAI, ModeCLI), RuntimeOf(Google, ModeCLI)} {
		p, _ := runtime.ModelProvider()
		if err := RequireToolPolicySupport(p, runtime.Mode, Permissions{Tools: claudeAllow}); err != nil {
			t.Errorf("%s refused an allowlist of tools it does not have: %v", runtime, err)
		}
	}

	mixed := Permissions{Tools: Tools{"Read": ToolPolicyAllow, "shell": ToolPolicyAllow, "exec_command": ToolPolicyAllow}}
	err := RequireToolPolicySupport(OpenAI, ModeAgent, mixed)
	if err == nil {
		t.Fatal("codex-agent dropped an allow for its own exec_command alongside portable ones")
	}
	if want := "(exec_command)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should name exec_command and only exec_command", err)
	}
}

// TestRequireToolPolicySupport_ForeignDenyStaysLoud pins the boundary of that
// relaxation. Claude's Bash is codex's shell under another name, so a deny or ask
// on a foreign name still describes a capability the runtime has; dropping it
// would hand the agent the very tool the spec forbade. Both must keep failing.
func TestRequireToolPolicySupport_ForeignDenyStaysLoud(t *testing.T) {
	for _, policy := range []ToolPolicy{ToolPolicyDeny, ToolPolicyAsk} {
		err := RequireToolPolicySupport(OpenAI, ModeAgent, Permissions{Tools: Tools{"Bash": policy}})
		if err == nil {
			t.Errorf("codex-agent silently dropped a foreign %s; want a loud refusal", policy)
			continue
		}
		if !strings.Contains(err.Error(), "Bash") {
			t.Errorf("%s: error %q does not name the offending tool", policy, err)
		}
	}
}

// TestRequireToolPolicySupport_UnknownNamesAreIgnored pins what translation
// does with names the runtime has no tool for: a name no agent declares is
// ignored on an agent runtime (UnsupportedPermissions warns when it is a deny),
// and the API modes ignore agent built-ins but keep every other name, which can
// only be one of the caller's own tools and so stays refused.
func TestRequireToolPolicySupport_UnknownNamesAreIgnored(t *testing.T) {
	if err := RequireToolPolicySupport(OpenAI, ModeAgent, Permissions{Tools: Tools{"NotATool": ToolPolicyDeny}}); err != nil {
		t.Errorf("codex-agent refused a deny for a name it has no tool for: %v", err)
	}
	if err := RequireToolPolicySupport(OpenAI, ModeAPI, Permissions{Tools: Tools{"Read": ToolPolicyAllow, "Bash": ToolPolicyDeny}}); err != nil {
		t.Errorf("openai api refused a policy on agent built-ins it does not ship: %v", err)
	}
	err := RequireToolPolicySupport(OpenAI, ModeAPI, Permissions{Tools: Tools{"lookup_invoice": ToolPolicyDeny}})
	if err == nil || !strings.Contains(err.Error(), "lookup_invoice") {
		t.Errorf("openai api must keep refusing a non-built-in name, got %v", err)
	}
}
