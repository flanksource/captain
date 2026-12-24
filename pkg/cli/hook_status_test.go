package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/flanksource/captain/pkg/codexconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunHookStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cache := filepath.Join(home, "cache")
	t.Setenv("XDG_CACHE_HOME", cache)
	hookBin := fakeCaptainHook(t)
	codexPath := filepath.Join(home, ".codex", "config.toml")
	codexconfig.SetPathForTesting(codexPath)
	t.Cleanup(func() { codexconfig.SetPathForTesting("") })
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	serve := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/health", r.URL.Path)
	}))
	t.Cleanup(serve.Close)
	stateDir := filepath.Join(cache, "captain", "session")

	t.Run("reports nothing installed", func(t *testing.T) {
		report, err := RunHookStatus(HookStatusOptions{})
		require.NoError(t, err)
		assert.Equal(t, []HookInstallStatus{
			{Agent: "claude", Status: HookMissing, Target: settingsPath, Detail: "no captain-hook entries; run `captain hook install`"},
			{Agent: "codex", Status: HookMissing, Target: codexPath, Detail: "no notify program; run `captain hook install`"},
		}, report.Agents)
		assert.Equal(t, stateDir, report.StateDir)
	})

	t.Run("reads the binary and serve URL back from the installed hooks", func(t *testing.T) {
		installed, err := RunHookMonitorInstall(HookMonitorInstallOptions{Claude: true, Codex: true, URL: serve.URL})
		require.NoError(t, err)

		report, err := RunHookStatus(HookStatusOptions{})

		require.NoError(t, err)
		assert.Equal(t, HookReport{
			Agents: []HookInstallStatus{
				{Agent: "claude", Status: HookInstalled, Target: settingsPath, Detail: "8 hooks"},
				{Agent: "codex", Status: HookInstalled, Target: codexPath, Detail: "notify"},
			},
			Binary: hookBin, StateDir: stateDir, ServeURL: serve.URL, Serve: "reachable (HTTP 200)",
		}, report)
		assert.Equal(t, report.Binary, installed.Binary, "install prints the same destinations")
		assert.Equal(t, report.ServeURL, installed.ServeURL)
		assert.Equal(t, report.StateDir, installed.StateDir)
	})

	t.Run("flags a partial Claude install and a foreign codex notifier", func(t *testing.T) {
		data, err := os.ReadFile(settingsPath)
		require.NoError(t, err)
		var settings map[string]any
		require.NoError(t, json.Unmarshal(data, &settings))
		delete(settings["hooks"].(map[string]any), "SessionEnd")
		data, err = json.Marshal(settings)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(settingsPath, data, 0o644))
		require.NoError(t, os.WriteFile(codexPath, []byte(`notify = ["/Apps/SkyComputerUseClient", "turn-ended"]`+"\n"), 0o644))

		report, err := RunHookStatus(HookStatusOptions{})

		require.NoError(t, err)
		assert.Equal(t, []HookInstallStatus{
			{Agent: "claude", Status: HookPartial, Target: settingsPath, Detail: "7 of 8 hooks; run `captain hook install`"},
			{Agent: "codex", Status: HookConflict, Target: codexPath, Detail: "notify runs SkyComputerUseClient, not captain-hook"},
		}, report.Agents)
	})

	t.Run("says when serve is down", func(t *testing.T) {
		serve.Close()
		report, err := RunHookStatus(HookStatusOptions{})
		require.NoError(t, err)
		assert.Equal(t, serve.URL, report.ServeURL)
		assert.Equal(t, "not reachable: events are dropped until `captain serve` runs (the daily recon backfills them)", report.Serve)
	})
}
