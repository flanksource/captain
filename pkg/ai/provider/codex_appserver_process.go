package provider

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/codexhome"
	"github.com/flanksource/clicky/exec"
)

// newCodexAppServerProcess builds the app-server command. codexHome, when set,
// is the isolated home for this run's access and command restrictions.
func newCodexAppServerProcess(cfg ai.Config, home codexhome.Home) *exec.Process {
	args := []string{"app-server", "-c", fmt.Sprintf("tools.experimental_request_user_input.enabled=%t", cfg.OnApproval != nil)}
	args = append(args, "-c", "features.default_mode_request_user_input=false")
	if cfg.APIURL != "" {
		args = append(args, codexProviderOverride(cfg.APIURL)...)
	}
	if home.SkipMemory || home.ReadOnly {
		args = append(args, "-c", "sqlite_home="+strconv.Quote(home.SQLite))
	}
	if home.SkipMemory {
		args = append(args, "-c", "memories.use_memories=false", "-c", "memories.generate_memories=false", "-c", "features.memories=false")
	}
	if home.SkipSkills {
		args = append(args, "-c", "skills.include_instructions=false", "-c", "skills.bundled.enabled=false")
	}
	if home.SkipHooks {
		args = append(args, "-c", "features.hooks=false")
	}
	if home.SkipProject {
		args = append(args, "-c", "project_doc_max_bytes=0")
	}
	process := exec.NewExec("codex", args...)
	if cfg.APIKey != "" {
		process.WithEnv(map[string]string{"OPENAI_API_KEY": cfg.APIKey})
	}
	if home.Path != "" {
		process.WithEnv(map[string]string{"CODEX_HOME": home.Path, "CODEX_SQLITE_HOME": home.SQLite})
	}
	return process
}

func codexRunHome(req ai.Request) (codexhome.Home, error) {
	if err := api.RequireToolPolicySupport(api.OpenAI, api.ModeAgent, req.Permissions); err != nil {
		return codexhome.Home{}, err
	}
	_, prefixes := req.Permissions.Tools.SplitCommandDenies(api.RuntimeOf(api.OpenAI, api.ModeAgent))
	cwd, err := codexRunCwd(req)
	if err != nil {
		return codexhome.Home{}, err
	}
	m := req.Memory
	bare := m.Bare || req.Permissions.HasPreset(api.PresetBare)
	return codexhome.Prepare(codexhome.Request{
		Cwd: cwd, Denies: prefixes,
		Options: codexhome.Options{ReadOnly: req.Permissions.EffectiveAccess().ReadOnly(),
			SkipUser: bare || m.SkipUser, SkipProject: bare || m.SkipProject, SkipMemory: bare || m.SkipMemory,
			SkipHooks: bare || m.SkipHooks, SkipSkills: bare || m.SkipSkills},
	})
}

func appServerProcessError(err error, stderr string) error {
	if detail := strings.TrimSpace(stderr); detail != "" {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}
