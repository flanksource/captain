package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexconfig"
	"github.com/flanksource/captain/pkg/container"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/state"
)

type HookMonitorNotifyOptions struct {
	Provider string // claude | codex
	URL      string // serve base URL override; default $CAPTAIN_SERVER_URL
}

// RunHookMonitorNotify runs captain-hook's notify in-process, for hook entries
// installed before captain-hook existed that still invoke the captain binary.
// It always exits 0 with empty stdout, like captain-hook.
func RunHookMonitorNotify(opts HookMonitorNotifyOptions, args []string) error {
	runHookInProcess(append(append([]string{opts.Provider, "notify"}, urlFlag(opts.URL)...), args...))
	return nil
}

type HookMonitorStatuslineOptions struct {
	URL string
}

// RunHookMonitorStatusline runs captain-hook's statusline in-process for
// statusLine commands installed before captain-hook existed.
func RunHookMonitorStatusline(opts HookMonitorStatuslineOptions) error {
	runHookInProcess(append([]string{"claude", "statusline"}, urlFlag(opts.URL)...))
	return nil
}

func urlFlag(url string) []string {
	if url == "" {
		return nil
	}
	return []string{"--url", url}
}

func runHookInProcess(args []string) {
	dir, err := state.DefaultDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "captain hook: %v\n", err)
		return
	}
	environment := map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			environment[key] = value
		}
	}
	hook.Run(hook.Process{
		Args: args, Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Environment: environment, ParentPID: os.Getppid(), Store: state.Store{Dir: dir},
	})
}

type HookMatrixOptions struct{}

// RunHookMatrix lists the hook catalog's declared messaging capabilities.
func RunHookMatrix(HookMatrixOptions) (any, error) {
	return hook.Capabilities, nil
}

type HookMonitorInstallOptions struct {
	Claude      bool   `flag:"claude" help:"Install the Claude Code hooks into ~/.claude/settings.json; --claude=false skips Claude" default:"true"`
	Codex       bool   `flag:"codex" help:"Install codex's notify program into ~/.codex/config.toml; --codex=false skips codex" default:"true"`
	Timeout     int    `flag:"timeout" help:"Override every notify hook's timeout in seconds (default: the catalog's)"`
	URL         string `flag:"url" help:"Captain serve base URL baked into the hook command (for non-default ports)"`
	CaptureCost bool   `flag:"capture-cost" help:"Capture Claude's client-estimated session cost by configuring a custom status line"`
}

// RunHookMonitorInstall installs captain-hook user-wide from the hook catalog:
// Claude Code hooks in ~/.claude/settings.json and codex's notify program in
// ~/.codex/config.toml. It reports one status per agent and where the hooks
// write: the state directory and the serve URL. Entries an earlier
// captain install wrote are replaced.
func RunHookMonitorInstall(opts HookMonitorInstallOptions) (HookReport, error) {
	if !opts.Claude && !opts.Codex {
		return HookReport{}, fmt.Errorf("nothing to install: both --claude and --codex are false")
	}
	hookPath, err := hook.ResolveBinary()
	if err != nil {
		return HookReport{}, err
	}
	claudeStatus := []HookInstallStatus{{Agent: "claude", Status: HookSkipped, Detail: "--claude=false"}}
	if opts.Claude {
		if claudeStatus, err = installClaudeHooks(hookPath, opts); err != nil {
			return HookReport{}, err
		}
	}
	codexStatus := HookInstallStatus{Agent: "codex", Status: HookSkipped, Detail: "--codex=false"}
	if opts.Codex {
		if codexStatus, err = installCodexNotify(hookPath, opts.URL); err != nil {
			return HookReport{}, err
		}
	}
	return hookReport(append(claudeStatus, codexStatus), hookPath, opts.URL)
}

// installClaudeHooks installs every catalog hook, then the cost status line
// when asked, reporting the hooks as one row and the status line as another.
func installClaudeHooks(hookPath string, opts HookMonitorInstallOptions) ([]HookInstallStatus, error) {
	statusLineTarget := ""
	if opts.CaptureCost {
		projectStatusLine, alreadyInstalled, err := higherPrecedenceClaudeStatusLine()
		if err != nil {
			return nil, err
		}
		if projectStatusLine != "" && !alreadyInstalled {
			return nil, fmt.Errorf("%s defines a higher-precedence Claude statusLine; compose cost capture there or remove it before installing user-wide capture", projectStatusLine)
		}
		statusLineTarget = projectStatusLine
	}
	target, err := ensureUserClaudeSettings()
	if err != nil {
		return nil, err
	}
	actions := map[HookInstallAction]int{}
	for _, h := range hook.ClaudeHooks {
		entry := claudeHookEntry{
			Event: h.Event, Command: h.Command(hookPath, opts.URL), Timeout: h.Timeout,
			Async: h.Async, AsyncRewake: h.AsyncRewake,
			Owns: []string{strings.Join(h.Args, " "), hook.LegacyClaudeCommand},
		}
		if opts.Timeout > 0 && !h.Async {
			entry.Timeout = opts.Timeout
		}
		action, err := installHook(target, entry)
		if err != nil {
			return nil, err
		}
		actions[action]++
	}
	statuses := []HookInstallStatus{{Agent: "claude", Status: overallAction(actions), Target: target, Detail: hookActionDetail(actions)}}
	if !opts.CaptureCost {
		return statuses, nil
	}
	if statusLineTarget == "" {
		statusLineTarget = target
	}
	action, err := installClaudeStatusLine(statusLineTarget, hook.StatusLineCommand(hookPath, opts.URL))
	if err != nil {
		return nil, err
	}
	return append(statuses, HookInstallStatus{
		Agent: "claude statusline", Status: action, Target: statusLineTarget,
		Detail: "cost estimate; a missed report retries on Claude's next refresh",
	}), nil
}

func installCodexNotify(hookPath, url string) (HookInstallStatus, error) {
	change, err := codexconfig.SetNotify(hook.CodexNotify(hookPath, url))
	if err != nil {
		return HookInstallStatus{}, err
	}
	status := HookInstallStatus{Agent: "codex", Target: change.Path}
	switch change.Action {
	case codexconfig.NotifyCreated:
		status.Status, status.Detail = HookInstalled, "notify set in a new config.toml"
	case codexconfig.NotifyInstalled:
		status.Status, status.Detail = HookInstalled, "notify set"
	case codexconfig.NotifyUpdated:
		status.Status, status.Detail = HookUpdated, "notify updated"
	case codexconfig.NotifyForeign:
		status.Status = HookConflict
		status.Detail = fmt.Sprintf("notify already runs %s; codex allows one notify program, so captain-hook was not installed (remove it, or pass --codex=false)",
			foreignProgram(change.Current))
	default:
		status.Status, status.Detail = HookUnchanged, "notify unchanged"
	}
	return status, nil
}

// foreignProgram names a notify argv by its executable.
func foreignProgram(argv []string) string {
	if len(argv) == 0 {
		return "another program"
	}
	return filepath.Base(argv[0])
}

// overallAction summarises per-hook actions: installed or unchanged when every
// hook was, updated when the install changed some but not all from scratch.
func overallAction(actions map[HookInstallAction]int) HookInstallAction {
	switch {
	case len(actions) == 1 && actions[HookInstalled] > 0:
		return HookInstalled
	case len(actions) == 1 && actions[HookUnchanged] > 0:
		return HookUnchanged
	default:
		return HookUpdated
	}
}

// hookActionDetail is e.g. "8 hooks installed" or "8 hooks: 1 updated, 7 unchanged".
func hookActionDetail(actions map[HookInstallAction]int) string {
	total := 0
	var parts []string
	for _, action := range []HookInstallAction{HookInstalled, HookUpdated, HookUnchanged} {
		if n := actions[action]; n > 0 {
			total += n
			parts = append(parts, fmt.Sprintf("%d %s", n, action))
		}
	}
	if len(parts) == 1 {
		return fmt.Sprintf("%d hooks %s", total, strings.TrimPrefix(parts[0], fmt.Sprintf("%d ", total)))
	}
	return fmt.Sprintf("%d hooks: %s", total, strings.Join(parts, ", "))
}

// higherPrecedenceClaudeStatusLine returns the effective project status-line
// file in Claude's precedence order: Git-root local, legacy launch-directory
// local, then launch-directory shared settings.
func higherPrecedenceClaudeStatusLine() (string, bool, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", false, fmt.Errorf("resolve current project for Claude statusLine: %w", err)
	}
	targets := make([]string, 0, 3)
	if runtime.GOOS != "windows" {
		gitRoot := container.FindGitRoot(cwd)
		home, _ := os.UserHomeDir()
		if gitRoot != "" && gitRoot != cwd && filepath.Clean(gitRoot) != filepath.Clean(home) {
			targets = append(targets, filepath.Join(gitRoot, ".claude", "settings.local.json"))
		}
	}
	targets = append(targets,
		filepath.Join(cwd, ".claude", "settings.local.json"),
		filepath.Join(cwd, ".claude", "settings.json"),
	)
	for _, target := range targets {
		data, err := os.ReadFile(target)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", false, fmt.Errorf("reading %s: %w", target, err)
		}
		var settings map[string]any
		if err := json.Unmarshal(data, &settings); err != nil {
			return "", false, fmt.Errorf("parsing %s: %w", target, err)
		}
		raw, exists := settings["statusLine"]
		if !exists {
			continue
		}
		statusLine, _ := raw.(map[string]any)
		command, _ := statusLine["command"].(string)
		return target, statusLineMarker(command) >= 0, nil
	}
	return "", false, nil
}

// installClaudeStatusLine wraps an existing command as the downstream side of
// a pipeline. Captain passes stdin through byte-for-byte, preserving the user's
// rendered status line; without an existing command its output is discarded.
func installClaudeStatusLine(target, captainCommand string) (HookInstallAction, error) {
	data, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", target, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", fmt.Errorf("parsing %s: %w", target, err)
	}
	action := HookInstalled
	if raw, exists := settings["statusLine"]; exists {
		statusLine, ok := raw.(map[string]any)
		if !ok {
			return "", fmt.Errorf("%s statusLine is not a command object; cannot compose session cost capture", target)
		}
		command, _ := statusLine["command"].(string)
		if marker := statusLineMarker(command); marker >= 0 {
			var suffix string
			if separator := strings.Index(command, " | ("); separator > marker {
				suffix = command[separator:]
			} else if strings.HasSuffix(command, " >/dev/null") {
				suffix = " >/dev/null"
			} else {
				return "", fmt.Errorf("%s has an unrecognized Captain statusLine wrapper; cannot update session cost capture", target)
			}
			updatedCommand := captainCommand + suffix
			if command == updatedCommand {
				return HookUnchanged, nil
			}
			statusLine["command"] = updatedCommand
			action = HookUpdated
		} else {
			if kind, _ := statusLine["type"].(string); kind != "command" || strings.TrimSpace(command) == "" {
				return "", fmt.Errorf("%s statusLine must have type=command and a command to compose session cost capture", target)
			}
			statusLine["command"] = captainCommand + " | (" + command + ")"
		}
	} else {
		settings["statusLine"] = map[string]any{
			"type": "command", "command": captainCommand + " >/dev/null",
		}
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode %s statusLine: %w", target, err)
	}
	if err := os.WriteFile(target, append(out, '\n'), 0o644); err != nil {
		return "", fmt.Errorf("writing %s: %w", target, err)
	}
	return action, nil
}

// ensureUserClaudeSettings returns the user-level settings.json path, creating
// an empty file when missing — monitoring hooks are user-level infrastructure
// and must be installable on a fresh machine.
func ensureUserClaudeSettings() (string, error) {
	target := filepath.Join(claude.GetClaudeHome(), "settings.json")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", fmt.Errorf("ensure %s: %w", filepath.Dir(target), err)
		}
		if err := os.WriteFile(target, []byte("{}\n"), 0o644); err != nil {
			return "", fmt.Errorf("create %s: %w", target, err)
		}
	}
	return target, nil
}

// statusLineMarker is the offset of the captain-owned part of a statusLine
// command, or -1 when captain does not own it.
func statusLineMarker(command string) int {
	for _, marker := range hook.StatusLineMarkers {
		if at := strings.Index(command, marker); at >= 0 {
			return at
		}
	}
	return -1
}
