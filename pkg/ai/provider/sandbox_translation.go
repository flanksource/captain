package provider

import (
	"encoding/json"
	"fmt"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
)

// permissionMode is the run's posture. It comes from permissions, not from the
// sandbox: the isolation boundary and whether the agent asks before acting vary
// independently, so a run with no sandbox can still ask for plan.
func permissionMode(req ai.Request) api.PermissionMode {
	return req.Permissions.Mode
}

func validatePermissionMode(runtime api.Runtime, mode api.PermissionMode) error {
	if mode == "" || api.PermissionCapabilitiesFor(runtime).ModeSupport(mode).Honoured() {
		return nil
	}
	return fmt.Errorf("permissions.mode %q is not supported by %s", mode, runtime)
}

// rejectUnsupportedDirectories refuses permissions.directories on a runtime that
// has no way to widen its tool scope.
//
// The grant is the difference between a run that reads its worktree's parent
// checkout and one that stops to ask a person about it, so accepting it and
// dropping it would not degrade quietly — it would reinstate exactly the stall
// the field exists to prevent, on a runtime the caller believes is configured.
// Every runtime that can honour it does; the rest say so.
func rejectUnsupportedDirectories(runtime api.Runtime, permissions api.Permissions) error {
	dirs := permissions.CleanDirectories()
	if len(dirs) == 0 {
		return nil
	}
	return fmt.Errorf("permissions.directories is not supported by %s: %s has no flag to widen tool access beyond the working directory",
		runtime, runtime)
}

func claudeSettingsDocument(req ai.Request, monitorBinary string) ([]byte, error) {
	settings := map[string]any{}
	if req.Sandbox != nil {
		sandbox, err := api.TranslateClaudeSandbox(api.RuntimeOf(api.Anthropic, api.ModeCLI), *req.Sandbox)
		if err != nil {
			return nil, err
		}
		settings["sandbox"] = sandbox
	}
	if env, err := api.ClaudeRequestTimeoutEnv(req.Budget); err != nil {
		return nil, err
	} else if len(env) > 0 {
		// Claude Code applies its settings' env to itself, which reaches it
		// inside any sandbox the CLI runs in, as a process variable would not.
		settings["env"] = env
	}
	if monitorBinary != "" {
		monitor, err := claudeMonitorSettings(monitorBinary)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(monitor, &settings); err != nil {
			return nil, fmt.Errorf("merge Claude monitor settings: %w", err)
		}
	}
	if len(settings) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode Claude settings: %w", err)
	}
	return data, nil
}

// translateCodexSandbox takes the whole request rather than the sandbox alone so
// the isolation boundary and the posture cannot be passed as a mismatched pair.
func translateCodexSandbox(runtime api.Runtime, req ai.Request) (api.CodexSandboxTranslation, error) {
	return api.TranslateCodexSandbox(runtime, req.Sandbox, req.Permissions.Mode)
}
