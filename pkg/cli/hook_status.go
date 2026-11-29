package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexconfig"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/flanksource/clicky/api"
)

// HookReport is what `captain hook install` and `captain hook status` print:
// one row per agent, then where the installed hooks write.
type HookReport struct {
	Agents []HookInstallStatus `json:"agents" pretty:"label=Agents,table"`
	// Binary is the captain-hook the agents run.
	Binary string `json:"binary" pretty:"label=Hook binary"`
	// StateDir holds each live session's state file and inbox.
	StateDir string `json:"stateDir" pretty:"label=State and inbox"`
	// ServeURL is the captain serve the hooks post lifecycle events to.
	ServeURL string `json:"serveUrl" pretty:"label=Events posted to"`
	Serve    string `json:"serve" pretty:"label=Serve"`
}

var _ api.TableProvider = HookInstallStatus{}

func (s HookInstallStatus) Columns() []api.ColumnDef {
	return []api.ColumnDef{
		api.Column("agent").Label("Agent").Build(),
		api.Column("status").Label("Status").Build(),
		api.Column("target").Label("Config").Build(),
		api.Column("detail").Label("Detail").Build(),
	}
}

func (s HookInstallStatus) Row() map[string]any {
	style := map[HookInstallAction]string{
		HookInstalled: "text-green-600", HookUpdated: "text-green-600", HookRemoved: "text-green-600",
		HookPartial: "text-yellow-600", HookConflict: "text-red-600", HookMissing: "text-red-600",
	}[s.Status]
	if style == "" {
		style = "text-gray-500"
	}
	return map[string]any{
		"agent":  s.Agent,
		"status": api.Text{}.Append(string(s.Status), style),
		"target": s.Target,
		"detail": s.Detail,
	}
}

func (r HookReport) Pretty() api.Text {
	return api.Text{}.Add(api.NewTableFrom(r.Agents)).
		NewLine().Add(infoRow("Hook binary", r.Binary)).
		NewLine().Add(infoRow("State and inbox", r.StateDir)).
		NewLine().Add(infoRow("Events posted to", r.ServeURL+" — "+r.Serve))
}

type HookStatusOptions struct{}

const runInstall = "run `captain hook install`"

// RunHookStatus reports what is installed in each agent's configuration, and
// reads the captain-hook binary and serve URL back from those entries.
func RunHookStatus(HookStatusOptions) (HookReport, error) {
	claudeStatus, claudeLine, err := claudeHookStatus()
	if err != nil {
		return HookReport{}, err
	}
	codexStatus, codexLine, err := codexHookStatus()
	if err != nil {
		return HookReport{}, err
	}
	line := claudeLine
	if line == nil {
		line = codexLine
	}
	binary, url := "", ""
	if line != nil {
		binary, url = line.Binary, line.URL
	} else if resolved, err := hook.ResolveBinary(); err == nil {
		binary = resolved
	}
	return hookReport(append(claudeStatus, codexStatus), binary, url)
}

// hookReport adds the hooks' destinations to agent rows. url "" is the serve
// URL captain-hook falls back to: CAPTAIN_SERVER_URL, else the default.
func hookReport(agents []HookInstallStatus, binary, url string) (HookReport, error) {
	stateDir, err := state.DefaultDir()
	if err != nil {
		return HookReport{}, err
	}
	if url == "" {
		url = hook.ServeURL()
	}
	return HookReport{Agents: agents, Binary: binary, StateDir: stateDir, ServeURL: url, Serve: probeServe(url)}, nil
}

func probeServe(url string) string {
	client := http.Client{Timeout: time.Second}
	resp, err := client.Get(strings.TrimRight(url, "/") + "/health")
	if err != nil {
		return "not reachable: events are dropped until `captain serve` runs (the daily recon backfills them)"
	}
	_ = resp.Body.Close()
	return fmt.Sprintf("reachable (HTTP %d)", resp.StatusCode)
}

func claudeHookStatus() ([]HookInstallStatus, *hook.CommandLine, error) {
	target := filepath.Join(claude.GetClaudeHome(), "settings.json")
	status := HookInstallStatus{Agent: "claude", Status: HookMissing, Target: target, Detail: "no captain-hook entries; " + runInstall}
	data, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return []HookInstallStatus{status}, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", target, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, nil, fmt.Errorf("parsing %s: %w", target, err)
	}
	hooks, _ := settings["hooks"].(map[string]any)
	installed, legacy := 0, false
	var line *hook.CommandLine
	for _, h := range hook.ClaudeHooks {
		for _, command := range claudeEventCommands(hooks[h.Event]) {
			legacy = legacy || strings.Contains(command, hook.LegacyClaudeCommand)
			if parsed, ok := hook.ParseCommand(command); ok && slices.Equal(parsed.Args, h.Args) {
				installed++
				if line == nil {
					line = &parsed
				}
				break
			}
		}
	}
	switch {
	case installed == len(hook.ClaudeHooks) && !legacy:
		status.Status, status.Detail = HookInstalled, fmt.Sprintf("%d hooks", installed)
	case installed > 0 || legacy:
		status.Status, status.Detail = HookPartial, fmt.Sprintf("%d of %d hooks; %s", installed, len(hook.ClaudeHooks), runInstall)
	}
	statuses := []HookInstallStatus{status}
	if statusLine, ok := settings["statusLine"].(map[string]any); ok {
		if command, _ := statusLine["command"].(string); statusLineMarker(command) >= 0 {
			statuses = append(statuses, HookInstallStatus{Agent: "claude statusline", Status: HookInstalled, Target: target, Detail: "cost estimate"})
		}
	}
	return statuses, line, nil
}

func claudeEventCommands(matchers any) []string {
	var commands []string
	for _, m := range asSlice(matchers) {
		matcher, _ := m.(map[string]any)
		for _, h := range asSlice(matcher["hooks"]) {
			entry, _ := h.(map[string]any)
			if command, ok := entry["command"].(string); ok {
				commands = append(commands, command)
			}
		}
	}
	return commands
}

func codexHookStatus() (HookInstallStatus, *hook.CommandLine, error) {
	path, argv, err := codexconfig.ReadNotify()
	if err != nil {
		return HookInstallStatus{}, nil, err
	}
	status := HookInstallStatus{Agent: "codex", Target: path}
	line, ok := hook.ParseArgv(argv)
	switch {
	case argv == nil:
		status.Status, status.Detail = HookMissing, "no notify program; "+runInstall
	case ok:
		status.Status, status.Detail = HookInstalled, "notify"
		return status, &line, nil
	case codexconfig.IsCaptainNotify(argv):
		status.Status, status.Detail = HookPartial, "legacy `captain hook monitor notify`; "+runInstall
	default:
		status.Status, status.Detail = HookConflict, "notify runs "+foreignProgram(argv)+", not captain-hook"
	}
	return status, nil, nil
}
