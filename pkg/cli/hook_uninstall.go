package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexconfig"
	"github.com/flanksource/captain/pkg/session/hook"
)

// HookRemoved is an uninstall that took captain's entries out.
const HookRemoved HookInstallAction = "removed"

type HookUninstallOptions struct {
	Claude bool `flag:"claude" help:"Remove captain-hook from ~/.claude/settings.json; --claude=false keeps Claude's hooks" default:"true"`
	Codex  bool `flag:"codex" help:"Remove captain-hook as codex's notify program; --codex=false keeps codex's" default:"true"`
}

// RunHookUninstall removes what RunHookMonitorInstall installed: captain-hook's
// Claude Code hooks (and the earlier `captain hook monitor notify` entries),
// its cost status line, restoring a status line it wrapped, and codex's notify
// program when it is captain's. Other hooks, bash-check included, stay.
func RunHookUninstall(opts HookUninstallOptions) ([]HookInstallStatus, error) {
	if !opts.Claude && !opts.Codex {
		return nil, fmt.Errorf("nothing to uninstall: both --claude and --codex are false")
	}
	statuses := []HookInstallStatus{{Agent: "claude", Status: HookSkipped, Detail: "--claude=false"}}
	if opts.Claude {
		var err error
		if statuses, err = uninstallClaudeHooks(); err != nil {
			return nil, err
		}
	}
	codexStatus := HookInstallStatus{Agent: "codex", Status: HookSkipped, Detail: "--codex=false"}
	if opts.Codex {
		change, err := codexconfig.RemoveNotify()
		if err != nil {
			return nil, err
		}
		codexStatus = HookInstallStatus{Agent: "codex", Target: change.Path, Status: HookUnchanged, Detail: "no captain notify"}
		switch change.Action {
		case codexconfig.NotifyRemoved:
			codexStatus.Status, codexStatus.Detail = HookRemoved, "notify removed"
		case codexconfig.NotifyForeign:
			codexStatus.Detail = "notify runs " + foreignProgram(change.Current) + ", not captain-hook; left in place"
		}
	}
	return append(statuses, codexStatus), nil
}

func uninstallClaudeHooks() ([]HookInstallStatus, error) {
	target := filepath.Join(claude.GetClaudeHome(), "settings.json")
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return []HookInstallStatus{{Agent: "claude", Status: HookUnchanged, Target: target, Detail: "no settings file"}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", target, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", target, err)
	}
	removed := removeCaptainHooks(settings)
	statuses := []HookInstallStatus{{Agent: "claude", Status: HookUnchanged, Target: target, Detail: "no captain-hook entries"}}
	if removed > 0 {
		statuses[0].Status, statuses[0].Detail = HookRemoved, fmt.Sprintf("%d hooks removed", removed)
	}
	statusLine, err := removeCaptainStatusLine(settings)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", target, err)
	}
	if statusLine != "" {
		statuses = append(statuses, HookInstallStatus{Agent: "claude statusline", Status: HookRemoved, Target: target, Detail: statusLine})
	}
	if removed == 0 && statusLine == "" {
		return statuses, nil
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(target, append(out, '\n'), 0o644); err != nil {
		return nil, fmt.Errorf("writing %s: %w", target, err)
	}
	return statuses, nil
}

// isCaptainMonitorHook reports whether a Claude hook command is one a captain
// install wrote: a catalog captain-hook command, or the legacy notify entry.
func isCaptainMonitorHook(command string) bool {
	if strings.Contains(command, hook.LegacyClaudeCommand) {
		return true
	}
	if !strings.Contains(command, hook.Binary) {
		return false
	}
	for _, h := range hook.ClaudeHooks {
		if strings.Contains(command, " "+strings.Join(h.Args, " ")) {
			return true
		}
	}
	return false
}

// removeCaptainHooks drops captain's command entries from every event, then
// any matcher and event left empty, and returns how many it dropped.
func removeCaptainHooks(settings map[string]any) int {
	hooks, _ := settings["hooks"].(map[string]any)
	removed := 0
	for event, raw := range hooks {
		var keptMatchers []any
		for _, m := range asSlice(raw) {
			matcher, ok := m.(map[string]any)
			if !ok {
				keptMatchers = append(keptMatchers, m)
				continue
			}
			var kept []any
			for _, h := range asSlice(matcher["hooks"]) {
				entry, _ := h.(map[string]any)
				if command, _ := entry["command"].(string); isCaptainMonitorHook(command) {
					removed++
					continue
				}
				kept = append(kept, h)
			}
			if len(kept) > 0 {
				matcher["hooks"] = kept
				keptMatchers = append(keptMatchers, matcher)
			}
		}
		if len(keptMatchers) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = keptMatchers
		}
	}
	if hooks != nil && len(hooks) == 0 {
		delete(settings, "hooks")
	}
	return removed
}

// removeCaptainStatusLine undoes installClaudeStatusLine: a wrapped status
// line gets its original command back, a drop-in one is deleted. It returns
// what it did, or "" when the status line is not captain's.
func removeCaptainStatusLine(settings map[string]any) (string, error) {
	statusLine, ok := settings["statusLine"].(map[string]any)
	if !ok {
		return "", nil
	}
	command, _ := statusLine["command"].(string)
	marker := statusLineMarker(command)
	if marker < 0 {
		return "", nil
	}
	rest := command[marker:]
	if at := strings.Index(rest, " | ("); at >= 0 && strings.HasSuffix(rest, ")") {
		original := rest[at+len(" | (") : len(rest)-1]
		statusLine["command"] = original
		return "restored " + original, nil
	}
	if strings.HasSuffix(rest, " >/dev/null") {
		delete(settings, "statusLine")
		return "removed captain's status line", nil
	}
	return "", fmt.Errorf("unrecognized captain statusLine wrapper %q; remove it manually", command)
}
