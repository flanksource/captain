package api

import "os"

// MonitorHooksEnv disables captain's session-monitoring hook injection when
// set to "off" — for fixtures and CI runs that need deterministic agent argv.
const MonitorHooksEnv = "CAPTAIN_MONITOR_HOOKS"

// MonitorHooksEnabled reports whether captain injects its session-monitoring
// hooks into an agent it launches. The hooks are captain infrastructure, not
// user hooks — Memory.SkipHooks does not suppress them. Bare runs and
// CAPTAIN_MONITOR_HOOKS=off opt out.
func MonitorHooksEnabled(spec Spec) bool {
	if os.Getenv(MonitorHooksEnv) == "off" {
		return false
	}
	return !spec.Memory.Bare && !spec.Permissions.HasPreset(PresetBare)
}
