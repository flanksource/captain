package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/rootcmd"
)

// TestMain first checks whether this process was exec'd as captain by the e2e
// specs (they run the test binary itself, with captainAsCaptainEnv set, instead
// of building cmd/captain). It must come before any test setup, which would
// otherwise replace the HOME and database settings the spec gave the child.
//
// Otherwise it forces every database DSN env var captainDSN consults
// (GAVEL_DB_DSN, GAVEL_GITHUB_CACHE_DSN, CAPTAIN_SESSION_DB_URL) to the
// unconnectable "off", overriding values inherited from a developer's shell, so
// unit tests degrade to uncached summarization instead of booting a postgres
// server or recording into a developer's real database (GAVEL_DB_DSN outranks
// CAPTAIN_SESSION_DB_URL, so "runs unrecorded" specs would see a session). Specs that want
// a real store open one explicitly (openCLIRecordDB, or a child env as in the
// gitagent e2e).
//
// It also gives the package its own HOME. Config loading now rejects removed
// keys loudly, so a developer's real ~/.captain.yaml could fail specs that never
// meant to read it — including the ones that shell out to a captain subprocess,
// which a path override inside this process would not reach. Individual tests
// still redirect captainconfig themselves when they need seeded settings; their
// cleanups reset the override to "use HOME", which now lands here.
//
// It lives in the external test package because rootcmd imports cli.
func TestMain(m *testing.M) {
	if os.Getenv("CAPTAIN_E2E_CODEX_LOGIN") == "1" && filepath.Base(os.Args[0]) == "codex" {
		dir := os.Getenv("CODEX_HOME")
		if !strings.HasPrefix(filepath.Base(dir), "captain-codex-login-") || strings.Join(os.Args[1:], " ") != "login --device-auth" {
			os.Exit(2)
		}
		seed := []byte(`{"tokens":{"access_token":"first","refresh_token":"private-refresh","id_token":"id","account_id":"team"}}`)
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), seed, 0600); err != nil {
			panic(err)
		}
		os.Exit(0)
	}
	if os.Getenv("CAPTAIN_E2E_AS_CAPTAIN") == "1" {
		os.Exit(rootcmd.Main(rootcmd.BuildInfo{Version: "dev", Commit: "unknown", Date: "unknown", Dirty: "unknown"}))
	}
	for _, env := range []string{"GAVEL_DB_DSN", "GAVEL_GITHUB_CACHE_DSN", "CAPTAIN_SESSION_DB_URL"} {
		_ = os.Setenv(env, "off")
	}
	home, err := os.MkdirTemp("", "captain-cli-home")
	if err != nil {
		panic("pkg/cli tests: isolate HOME: " + err.Error())
	}
	_ = os.Setenv("HOME", home)
	captainconfig.SetPathForTesting(filepath.Join(home, ".captain.yaml"))
	code := m.Run()
	_ = os.RemoveAll(home)
	os.Exit(code)
}
