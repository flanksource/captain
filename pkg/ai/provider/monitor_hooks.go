package provider

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/flanksource/captain/pkg/session/hook"
)

// hookBinary resolves the captain-hook the injected hooks invoke. This package
// is also linked into other binaries (gavel, tests), which may run where no
// captain-hook is installed; injection is then skipped with a warning, and the
// user-level `captain hook install` plus the monitor's recon cover the session.
func hookBinary() (string, bool) {
	binary, err := hook.ResolveBinary()
	if err != nil {
		log.Warnf("session monitoring hooks not injected: %v", err)
		return "", false
	}
	return binary, true
}

// claudeMonitorSettings is the --settings document injected into
// captain-launched claude CLI sessions so they record state and report
// lifecycle events even without the user-level hook install.
func claudeMonitorSettings(binary string) ([]byte, error) {
	data, err := json.Marshal(map[string]any{"hooks": hook.ClaudeSettings(binary, "")})
	if err != nil {
		return nil, fmt.Errorf("encode monitor hook settings: %w", err)
	}
	return data, nil
}

// writeClaudeSettings writes the composed native-sandbox and monitor-hook
// document to a temp file and returns its path with a cleanup.
func writeClaudeSettings(data []byte) (string, func(), error) {
	f, err := os.CreateTemp("", "captain-claude-hooks-*.json")
	if err != nil {
		return "", nil, fmt.Errorf("claude-cli: create monitor hooks settings file: %w", err)
	}
	path := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("claude-cli: write monitor hooks settings: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("claude-cli: close monitor hooks settings: %w", err)
	}
	return path, func() { _ = os.Remove(path) }, nil
}

// codexNotifyOverride renders the -c override installing captain-hook as
// codex's notify program for one invocation. A JSON string array is valid TOML.
func codexNotifyOverride(binary string) (string, error) {
	value, err := json.Marshal(hook.CodexNotify(binary, ""))
	if err != nil {
		return "", fmt.Errorf("encode codex notify override: %w", err)
	}
	return "notify=" + string(value), nil
}
