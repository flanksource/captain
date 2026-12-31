package claudeagent

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/flanksource/commons/xdg"

	"github.com/flanksource/commons/logger"
	"golang.org/x/sys/unix"
)

//go:embed agent.ts
var agentTS string

//go:embed protocol.ts
var protocolTS string

//go:embed elicitation.ts
var elicitationTS string

//go:embed messages.ts
var messagesTS string

//go:embed bash_guard.ts
var bashGuardTS string

//go:embed query_env.ts
var queryEnvTS string

//go:embed package.json
var agentPackageJSON string

// sharedAgentDir may hold a node_modules that an image installed for every user, whatever their HOME.
const sharedAgentDir = "/opt/captain/claude-agent"

// prepareAgentDir materialises the embedded bridge sources and package.json
// into a stable per-user cache directory so the supervised tsx process and `npm
// install` have a real working tree. The directory is reused across runs;
// writeIfChanged avoids spurious rewrites (and the npm reinstall they imply).
func prepareAgentDir() (string, error) {
	cacheDir, err := xdg.CacheDir()
	if err != nil {
		return "", fmt.Errorf("failed to get user cache dir: %w", err)
	}

	agentDir := filepath.Join(cacheDir, "captain", "claude-agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create agent dir %s: %w", agentDir, err)
	}

	sources := []struct{ name, content string }{
		{"agent.ts", agentTS},
		{"protocol.ts", protocolTS},
		{"elicitation.ts", elicitationTS},
		{"messages.ts", messagesTS},
		{"bash_guard.ts", bashGuardTS},
		{"query_env.ts", queryEnvTS},
		{"package.json", agentPackageJSON},
	}
	for _, source := range sources {
		if err := writeIfChanged(filepath.Join(agentDir, source.name), source.content); err != nil {
			return "", err
		}
	}
	return agentDir, nil
}

// writeIfChanged writes content to path only when it differs from what is
// already there, so an unchanged embed does not bump the mtime and trigger an
// unnecessary dependency reinstall.
func writeIfChanged(path, content string) error {
	existing, err := os.ReadFile(path)
	if err == nil && contentHash(existing) == contentHash([]byte(content)) {
		return nil
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

func contentHash(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// ensureDependencies links the pinned SDK from sharedDir, or installs it, when
// agentDir has none or its version differs. It fails loudly when npm is
// unavailable because the provider cannot run without the exact bridge contract
// declared in package.json.
func ensureDependencies(agentDir, sharedDir string) error {
	if current, err := dependenciesCurrent(os.ReadFile, agentDir); err != nil || current {
		return err
	}
	shared, err := dependenciesCurrent(os.ReadFile, sharedDir)
	if err != nil {
		return err
	}
	if shared {
		return linkSharedModules(agentDir, sharedDir)
	}
	npmPath, err := exec.LookPath("npm")
	if err != nil {
		return fmt.Errorf("npm not found in PATH (required to install the Claude Agent SDK): %w", err)
	}

	cmd := exec.Command(npmPath, "install")
	cmd.Dir = agentDir
	// The log output, not os.Stderr: a foreground run routes it through the
	// renderer that owns the terminal, so the install log is not drawn over it.
	out := logger.GetOutput()
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("npm install in %s failed: %w", agentDir, err)
	}
	return nil
}

// linkSharedModules replaces agentDir's node_modules with a link to the copy in
// sharedDir. The lock keeps runs that start together from removing each other's link.
func linkSharedModules(agentDir, sharedDir string) error {
	lock, err := os.OpenFile(filepath.Join(agentDir, "node_modules.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open the Claude Agent SDK lock: %w", err)
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	if current, err := dependenciesCurrent(os.ReadFile, agentDir); err != nil || current {
		return err
	}
	modules := filepath.Join(agentDir, "node_modules")
	if err := os.RemoveAll(modules); err != nil {
		return fmt.Errorf("remove the outdated %s: %w", modules, err)
	}
	if err := os.Symlink(filepath.Join(sharedDir, "node_modules"), modules); err != nil {
		return fmt.Errorf("link the shared Claude Agent SDK: %w", err)
	}
	return nil
}

func requiredSDKVersion() (string, error) {
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal([]byte(agentPackageJSON), &manifest); err != nil {
		return "", fmt.Errorf("parse embedded Claude Agent package manifest: %w", err)
	}
	version := strings.TrimSpace(manifest.Dependencies["@anthropic-ai/claude-agent-sdk"])
	if version == "" {
		return "", fmt.Errorf("embedded Claude Agent package manifest does not pin @anthropic-ai/claude-agent-sdk")
	}
	return version, nil
}

// findTsx resolves the tsx runner, preferring the version installed into the
// agent dir's node_modules over a global one.
func findTsx(agentDir string) (string, error) {
	localTsx := filepath.Join(agentDir, "node_modules", ".bin", "tsx")
	if _, err := os.Stat(localTsx); err == nil {
		return localTsx, nil
	}
	if path, err := exec.LookPath("tsx"); err == nil {
		return path, nil
	}
	return "", fmt.Errorf("tsx not found; install with: npm install -g tsx")
}

// nestingEnvOverrides returns environment overrides that blank out the
// CLAUDECODE* / CLAUDE_CODE_ENTRYPOINT markers the SDK uses to detect a nested
// session. clicky's exec always inherits os.Environ(), so these can't be
// dropped from the slice — blanking them (a falsy value the SDK ignores) is the
// equivalent strip. agent.ts also deletes them at startup as the authoritative
// guard.
func nestingEnvOverrides(environ []string) map[string]string {
	overrides := map[string]string{}
	for _, e := range environ {
		key, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(key, "CLAUDECODE") || key == "CLAUDE_CODE_ENTRYPOINT" {
			overrides[key] = ""
		}
	}
	return overrides
}

// bridgeModel renders the model for the agent.ts bridge. The id is already exact
// by the time it reaches here, so this only supplies a model for the bare agent
// sentinel, which names a family rather than a model.
func bridgeModel(model string) string {
	m := strings.TrimSpace(model)
	if m == "" || m == "claude" {
		return defaultModel
	}
	return m
}
