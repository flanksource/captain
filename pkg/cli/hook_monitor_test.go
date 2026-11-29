package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/flanksource/captain/pkg/codexconfig"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeCaptainHook puts an executable captain-hook first on PATH, since none is
// built next to the test binary.
func fakeCaptainHook(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, hook.Binary)
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return path
}

func TestRunHookMonitorInstallSkipsDisabledAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeCaptainHook(t)
	codexPath := filepath.Join(home, ".codex", "config.toml")
	codexconfig.SetPathForTesting(codexPath)
	t.Cleanup(func() { codexconfig.SetPathForTesting("") })
	settingsPath := filepath.Join(home, ".claude", "settings.json")

	t.Run("--codex=false leaves codex's config alone", func(t *testing.T) {
		report, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: false})
		require.NoError(t, err)
		require.Len(t, report.Agents, 2)
		assert.Equal(t, HookInstallStatus{Agent: "codex", Status: HookSkipped, Detail: "--codex=false"}, report.Agents[1])
		assert.NoFileExists(t, codexPath)
		assert.FileExists(t, settingsPath)
	})

	t.Run("--claude=false leaves Claude's settings alone", func(t *testing.T) {
		require.NoError(t, os.Remove(settingsPath))
		report, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: false, Codex: true})
		require.NoError(t, err)
		require.Len(t, report.Agents, 2)
		assert.Equal(t, HookInstallStatus{Agent: "claude", Status: HookSkipped, Detail: "--claude=false"}, report.Agents[0])
		assert.NoFileExists(t, settingsPath)
		assert.FileExists(t, codexPath)
	})

	t.Run("still installs Claude when codex already runs another notify program", func(t *testing.T) {
		foreign := "notify = [\"/Applications/Codex Computer Use.app/Contents/MacOS/SkyComputerUseClient\", \"turn-ended\"]\n"
		require.NoError(t, os.WriteFile(codexPath, []byte(foreign), 0o644))

		report, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true})

		require.NoError(t, err)
		require.Len(t, report.Agents, 2)
		assert.NotEqual(t, HookSkipped, report.Agents[0].Status)
		assert.Equal(t, HookInstallStatus{
			Agent: "codex", Status: HookConflict, Target: codexPath,
			Detail: "notify already runs SkyComputerUseClient; codex allows one notify program, so captain-hook was not installed (remove it, or pass --codex=false)",
		}, report.Agents[1])
		data, err := os.ReadFile(codexPath)
		require.NoError(t, err)
		assert.Equal(t, foreign, string(data), "the user's notifier is left untouched")
	})

	t.Run("refuses to install nothing", func(t *testing.T) {
		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{})
		require.ErrorContains(t, err, "nothing to install")
	})
}

func TestRunHookUninstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeCaptainHook(t)
	codexPath := filepath.Join(home, ".codex", "config.toml")
	codexconfig.SetPathForTesting(codexPath)
	t.Cleanup(func() { codexconfig.SetPathForTesting("") })
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	userHooks := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}],` +
		`"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/usr/local/bin/captain hook bash-check","timeout":120}]}]},` +
		`"statusLine":{"type":"command","command":"jq -r .cwd"}}`
	require.NoError(t, os.MkdirAll(filepath.Dir(settingsPath), 0o755))
	require.NoError(t, os.WriteFile(settingsPath, []byte(userHooks), 0o644))
	_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, CaptureCost: true})
	require.NoError(t, err)

	statuses, err := RunHookUninstall(HookUninstallOptions{Claude: true, Codex: true})

	require.NoError(t, err)
	assert.Equal(t, []HookInstallStatus{
		{Agent: "claude", Status: HookRemoved, Target: settingsPath, Detail: "8 hooks removed"},
		{Agent: "claude statusline", Status: HookRemoved, Target: settingsPath, Detail: "restored jq -r .cwd"},
		{Agent: "codex", Status: HookRemoved, Target: codexPath, Detail: "notify removed"},
	}, statuses)
	data, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	assert.JSONEq(t, userHooks, string(data), "only captain-hook's entries go; the user's hooks, bash-check and status line stay")
	codexData, err := os.ReadFile(codexPath)
	require.NoError(t, err)
	assert.NotContains(t, string(codexData), "notify")

	t.Run("a second uninstall finds nothing of captain's", func(t *testing.T) {
		statuses, err := RunHookUninstall(HookUninstallOptions{Claude: true, Codex: true})
		require.NoError(t, err)
		assert.Equal(t, []HookInstallStatus{
			{Agent: "claude", Status: HookUnchanged, Target: settingsPath, Detail: "no captain-hook entries"},
			{Agent: "codex", Status: HookUnchanged, Target: codexPath, Detail: "no captain notify"},
		}, statuses)
	})

	t.Run("--codex=false keeps codex's notify", func(t *testing.T) {
		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true})
		require.NoError(t, err)
		statuses, err := RunHookUninstall(HookUninstallOptions{Claude: true})
		require.NoError(t, err)
		assert.Equal(t, HookInstallStatus{Agent: "codex", Status: HookSkipped, Detail: "--codex=false"}, statuses[len(statuses)-1])
		codexData, err := os.ReadFile(codexPath)
		require.NoError(t, err)
		assert.Contains(t, string(codexData), "notify")
	})

	t.Run("removes the drop-in status line it created", func(t *testing.T) {
		require.NoError(t, os.WriteFile(settingsPath, []byte(`{}`), 0o644))
		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, CaptureCost: true})
		require.NoError(t, err)
		_, err = RunHookUninstall(HookUninstallOptions{Claude: true})
		require.NoError(t, err)
		data, err := os.ReadFile(settingsPath)
		require.NoError(t, err)
		assert.JSONEq(t, `{}`, string(data))
	})

	t.Run("does not create Claude's settings when there are none", func(t *testing.T) {
		require.NoError(t, os.Remove(settingsPath))
		statuses, err := RunHookUninstall(HookUninstallOptions{Claude: true})
		require.NoError(t, err)
		assert.Equal(t, HookInstallStatus{Agent: "claude", Status: HookUnchanged, Target: settingsPath, Detail: "no settings file"}, statuses[0])
		assert.NoFileExists(t, settingsPath)
	})
}

func TestRunHookMonitorInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	hookBin := fakeCaptainHook(t)
	codexPath := filepath.Join(home, ".codex", "config.toml")
	codexconfig.SetPathForTesting(codexPath)
	t.Cleanup(func() { codexconfig.SetPathForTesting("") })

	readHookEvents := func() map[string][]hook.ClaudeMatcher {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
		require.NoError(t, err)
		var settings struct {
			Hooks map[string][]hook.ClaudeMatcher `json:"hooks"`
		}
		require.NoError(t, json.Unmarshal(data, &settings))
		return settings.Hooks
	}
	notify := hook.ClaudeCommandHook{Type: "command", Command: hookBin + " claude notify", Timeout: 10}
	wait := hook.ClaudeCommandHook{Type: "command", Command: hookBin + " claude wait", Timeout: 86400, Async: true, AsyncRewake: true}
	one := func(h hook.ClaudeCommandHook) hook.ClaudeMatcher {
		return hook.ClaudeMatcher{Hooks: []hook.ClaudeCommandHook{h}}
	}
	wantHooks := map[string][]hook.ClaudeMatcher{
		"SessionStart":     {one(notify), one(wait)},
		"UserPromptSubmit": {one(notify)},
		"Stop":             {one(notify), one(wait)},
		"StopFailure":      {one(wait)},
		"SubagentStop":     {one(notify)},
		"SessionEnd":       {one(notify)},
	}

	report, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10})
	require.NoError(t, err)

	settingsPath := filepath.Join(home, ".claude", "settings.json")
	assert.Equal(t, []HookInstallStatus{
		{Agent: "claude", Status: HookInstalled, Target: settingsPath, Detail: "8 hooks installed"},
		{Agent: "codex", Status: HookInstalled, Target: codexPath, Detail: "notify set in a new config.toml"},
	}, report.Agents)
	assert.Equal(t, wantHooks, readHookEvents(), "every catalog hook installs once, running captain-hook")
	data, err := os.ReadFile(settingsPath)
	require.NoError(t, err)
	var settings map[string]any
	require.NoError(t, json.Unmarshal(data, &settings))
	assert.NotContains(t, settings, "statusLine", "cost capture must be opt-in")

	codexData, err := os.ReadFile(codexPath)
	require.NoError(t, err)
	assert.Contains(t, string(codexData), `notify = ["`+hookBin+`","codex","notify"]`)

	t.Run("legacy captain hook entries are replaced, not duplicated", func(t *testing.T) {
		legacy := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/old/captain hook monitor notify --provider claude","timeout":10}]}]}}`
		require.NoError(t, os.WriteFile(settingsPath, []byte(legacy), 0o644))
		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10})
		require.NoError(t, err)
		assert.Equal(t, wantHooks, readHookEvents())
	})

	t.Run("second install is idempotent", func(t *testing.T) {
		report, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10})
		require.NoError(t, err)
		assert.Equal(t, wantHooks, readHookEvents())
		assert.Equal(t, []HookInstallStatus{
			{Agent: "claude", Status: HookUnchanged, Target: settingsPath, Detail: "8 hooks unchanged"},
			{Agent: "codex", Status: HookUnchanged, Target: codexPath, Detail: "notify unchanged"},
		}, report.Agents)
	})

	t.Run("capture cost composes an existing status line", func(t *testing.T) {
		data, err := os.ReadFile(settingsPath)
		require.NoError(t, err)
		var settings map[string]any
		require.NoError(t, json.Unmarshal(data, &settings))
		settings["statusLine"] = map[string]any{"type": "command", "command": "jq -r .cwd"}
		data, err = json.MarshalIndent(settings, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(settingsPath, append(data, '\n'), 0o644))

		_, err = RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, CaptureCost: true})
		require.NoError(t, err)
		data, err = os.ReadFile(settingsPath)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &settings))
		statusLine := settings["statusLine"].(map[string]any)
		command := statusLine["command"].(string)
		assert.Contains(t, command, hookBin+" claude statusline")
		assert.Contains(t, command, "| (jq -r .cwd)")

		_, err = RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, URL: "http://localhost:1234", CaptureCost: true})
		require.NoError(t, err)
		_, err = RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, URL: "http://localhost:5678", CaptureCost: true})
		require.NoError(t, err)
		data, err = os.ReadFile(settingsPath)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(data, &settings))
		command = settings["statusLine"].(map[string]any)["command"].(string)
		assert.Contains(t, command, "--url http://localhost:5678")
		assert.NotContains(t, command, "http://localhost:1234")
		assert.Contains(t, command, "| (jq -r .cwd)", "updating Captain must preserve the existing status line")
	})

	for _, filename := range []string{"settings.json", "settings.local.json"} {
		t.Run("capture cost rejects higher precedence "+filename, func(t *testing.T) {
			project := t.TempDir()
			t.Chdir(project)
			require.NoError(t, os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/project\n"), 0o644))
			settingsDir := filepath.Join(project, ".claude")
			require.NoError(t, os.MkdirAll(settingsDir, 0o755))
			target := filepath.Join(settingsDir, filename)
			require.NoError(t, os.WriteFile(target, []byte(`{"statusLine":{"type":"command","command":"jq -r .cwd"}}`), 0o644))

			_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, CaptureCost: true})
			require.ErrorContains(t, err, target)
			require.ErrorContains(t, err, "higher-precedence Claude statusLine")
		})
	}

	t.Run("capture cost detects launch-directory shared settings", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0o755))
		launchDir := filepath.Join(root, "packages", "app")
		settingsDir := filepath.Join(launchDir, ".claude")
		require.NoError(t, os.MkdirAll(settingsDir, 0o755))
		target := filepath.Join(settingsDir, "settings.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"statusLine":{"type":"command","command":"jq -r .cwd"}}`), 0o644))
		t.Chdir(launchDir)

		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, CaptureCost: true})
		require.ErrorContains(t, err, target)
	})

	t.Run("capture cost updates effective git-root local wrapper", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(root, ".git"), 0o755))
		launchDir := filepath.Join(root, "packages", "app")
		require.NoError(t, os.MkdirAll(launchDir, 0o755))
		settingsDir := filepath.Join(root, ".claude")
		require.NoError(t, os.Mkdir(settingsDir, 0o755))
		target := filepath.Join(settingsDir, "settings.local.json")
		require.NoError(t, os.WriteFile(target, []byte(`{"statusLine":{"type":"command","command":"'/old/captain' hook monitor statusline --url 'http://localhost:1234' | (jq -r .cwd)"}}`), 0o644))
		t.Chdir(launchDir)

		_, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, Timeout: 10, URL: "http://localhost:5678", CaptureCost: true})
		require.NoError(t, err)
		data, err := os.ReadFile(target)
		require.NoError(t, err)
		var settings map[string]any
		require.NoError(t, json.Unmarshal(data, &settings))
		command := settings["statusLine"].(map[string]any)["command"].(string)
		assert.Contains(t, command, "--url http://localhost:5678")
		assert.NotContains(t, command, "/old/captain")
		assert.Contains(t, command, "| (jq -r .cwd)")
	})
}
