package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/flanksource/captain/pkg/bash"
	"github.com/flanksource/captain/pkg/claude"
)

type HookInstallOptions struct {
	Timeout int  `flag:"timeout" help:"Hook timeout in seconds" default:"120"`
	User    bool `flag:"user" help:"Install to ~/.claude/settings.json (user-global) instead of .claude/settings.json (project)" short:"u"`
}

type BashCheckOptions struct{}

func RunBashCheck(_ BashCheckOptions) (any, error) {
	if !claude.IsStdinPiped() {
		return nil, fmt.Errorf("bash-check must be called as a Claude Code PreToolUse hook (reads JSON from stdin)")
	}

	data, err := os.ReadFile("/dev/stdin")
	if err != nil {
		return nil, fmt.Errorf("reading stdin: %w", err)
	}

	var input claude.HookInput
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, fmt.Errorf("parsing hook input: %w", err)
	}

	var toolInput bash.BashToolInput
	if err := json.Unmarshal(input.ToolInput, &toolInput); err != nil || toolInput.Command == "" {
		writeHookOutput(claude.HookOutput{Continue: true})
		return nil, nil
	}

	cwd, _ := os.Getwd()
	result := bash.NewScanner(cwd, nil).Scan(toolInput.Command)

	if !result.Allowed {
		writeHookOutput(claude.HookOutput{
			Continue: true,
			HookSpecificOutput: &claude.HookSpecificOutput{
				PermissionDecision:       claude.PermissionDeny,
				PermissionDecisionReason: result.Violations[0].Message,
			},
		})
		return nil, nil
	}

	writeHookOutput(claude.HookOutput{Continue: true})
	return nil, nil
}

func writeHookOutput(output claude.HookOutput) {
	out, _ := json.Marshal(output)
	fmt.Println(string(out))
}

func RunBashCheckInstall(opts HookInstallOptions) (any, error) {
	captainPath, err := os.Executable()
	if err != nil {
		captainPath = "captain"
	}

	target, err := resolveSettingsTarget(opts.User)
	if err != nil {
		return nil, err
	}

	hookCommand := fmt.Sprintf("%s hook bash-check", captainPath)
	action, err := installHook(target, claudeHookEntry{
		Event: "PreToolUse", Matcher: "Bash", Command: hookCommand, Owns: []string{"hook bash-check"}, Timeout: opts.Timeout,
	})
	if err != nil {
		return nil, err
	}
	return HookInstallStatus{Agent: "claude", Status: action, Target: target, Detail: "PreToolUse Bash: " + hookCommand}, nil
}

func resolveSettingsTarget(userGlobal bool) (string, error) {
	if userGlobal {
		target := claude.GetClaudeHome() + "/settings.json"
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return "", fmt.Errorf("settings file not found: %s", target)
		}
		return target, nil
	}

	target := ".claude/settings.json"
	if _, err := os.Stat(target); os.IsNotExist(err) {
		// fall back to user-global
		target = claude.GetClaudeHome() + "/settings.json"
	}
	return target, nil
}

// HookInstallAction is what an install did for one agent or hook entry.
type HookInstallAction string

const (
	HookInstalled HookInstallAction = "installed"
	HookUpdated   HookInstallAction = "updated"
	HookUnchanged HookInstallAction = "unchanged"
	HookSkipped   HookInstallAction = "skipped"
	// HookConflict is an agent whose existing configuration captain will not overwrite.
	HookConflict HookInstallAction = "conflict"
	// HookMissing and HookPartial describe what `captain hook status` finds.
	HookMissing HookInstallAction = "missing"
	HookPartial HookInstallAction = "partial"
)

// HookInstallStatus is one agent's row in a hook install's report.
type HookInstallStatus struct {
	Agent  string            `json:"agent"`
	Status HookInstallAction `json:"status"`
	Target string            `json:"target,omitempty"`
	Detail string            `json:"detail,omitempty"`
}

// claudeHookEntry is one command hook captain installs into a Claude settings
// file. Owns lists substrings of commands captain wrote for this entry,
// including earlier spellings, so an install replaces them instead of adding a
// duplicate.
type claudeHookEntry struct {
	Event string
	// Matcher is PreToolUse tool matching (e.g. "Bash"); "" for lifecycle hooks.
	Matcher     string
	Command     string
	Owns        []string
	Timeout     int
	Async       bool
	AsyncRewake bool
}

func (e claudeHookEntry) owns(command string) bool {
	for _, marker := range e.Owns {
		if strings.Contains(command, marker) {
			return true
		}
	}
	return false
}

// apply writes e onto an existing command entry, reporting whether it changed.
func (e claudeHookEntry) apply(hook map[string]any) bool {
	want := map[string]any{"command": e.Command, "timeout": float64(e.Timeout), "async": e.Async, "asyncRewake": e.AsyncRewake}
	changed := false
	for key, value := range want {
		current, present := hook[key]
		if flag, isFlag := value.(bool); isFlag && !flag {
			if present {
				delete(hook, key)
				changed = true
			}
			continue
		}
		if current != value {
			hook[key] = value
			changed = true
		}
	}
	return changed
}

// installHook idempotently ensures entry exists for its event, updating the
// command entry captain owns in place when one exists.
func installHook(target string, entry claudeHookEntry) (HookInstallAction, error) {
	eventType := entry.Event
	data, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", target, err)
	}

	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", fmt.Errorf("parsing %s: %w", target, err)
	}

	hooks, _ := settings["hooks"].(map[string]any)
	if hooks == nil {
		hooks = make(map[string]any)
		settings["hooks"] = hooks
	}

	existingHooks, _ := hooks[eventType].([]any)
	action := HookInstalled
	updated := false
findExisting:
	for _, h := range existingHooks {
		m, ok := h.(map[string]any)
		if !ok {
			continue
		}
		for _, ih := range asSlice(m["hooks"]) {
			hook, _ := ih.(map[string]any)
			if cmd, _ := hook["command"].(string); entry.owns(cmd) {
				if !entry.apply(hook) {
					return HookUnchanged, nil
				}
				action = HookUpdated
				updated = true
				break findExisting
			}
		}
	}

	if !updated {
		command := map[string]any{"type": "command"}
		entry.apply(command)
		matcherEntry := map[string]any{"hooks": []any{command}}
		if entry.Matcher != "" {
			matcherEntry["matcher"] = entry.Matcher
		}

		hooks[eventType] = append(existingHooks, matcherEntry)
	}

	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(target, append(out, '\n'), 0644); err != nil {
		return "", fmt.Errorf("writing %s: %w", target, err)
	}
	return action, nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}
