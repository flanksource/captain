package codexhome

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
)

func policyRuleDirs(home, cwd string) []string {
	dirs := []string{filepath.Join(home, "rules"), filepath.FromSlash("/etc/codex/rules")}
	for _, dir := range projectLayers(cwd) {
		dirs = append(dirs, filepath.Join(dir, ".codex", "rules"))
	}
	return dirs
}

// CheckPolicy makes a malformed rule fatal before starting the thread. Codex
// can otherwise discard the entire local policy after a single parse warning.
func CheckPolicy(ctx context.Context, home, cwd string) error {
	args := []string{"execpolicy", "check"}
	dirs := policyRuleDirs(home, cwd)
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) && dir != dirs[0] {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".rules") {
				args = append(args, "--rules", filepath.Join(dir, entry.Name()))
			}
		}
	}
	// The checker parses every file without running the command.
	cmd := exec.CommandContext(ctx, "codex", append(args, "--", "true")...)
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("validate Codex command rules: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// PreparePolicy keeps concurrent servers with different rules apart. Include
// the user's rules in the snapshot so an existing restriction is never lost.
func PreparePolicy(prefixes [][]string) (string, error) {
	user, err := UserHome()
	if err != nil {
		return "", err
	}
	base, err := captainconfig.Home()
	if err != nil {
		return "", err
	}
	rules, err := policyFiles(user, prefixes)
	if err != nil {
		return "", err
	}
	identity, err := json.Marshal([]any{user, rules})
	if err != nil {
		return "", err
	}
	home := filepath.Join(base, "codex-policy", fmt.Sprintf("%x", sha256.Sum256(identity)))
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	if err := installRules(home, rules); err != nil {
		return "", err
	}
	for _, dir := range []string{"sessions", "skills"} {
		if err := os.MkdirAll(filepath.Join(user, dir), 0o700); err != nil {
			return "", err
		}
	}
	return linkHome(user, home, append(linked, "sessions", "skills", "hooks.json"))
}

func policyFiles(user string, prefixes [][]string) (map[string][]byte, error) {
	dir := filepath.Join(user, "rules")
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".rules") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		files["user-"+entry.Name()] = body
	}
	var rules bytes.Buffer
	for _, prefix := range prefixes {
		pattern, err := json.Marshal(prefix)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&rules, "prefix_rule(pattern=%s, decision=\"forbidden\")\n", pattern)
	}
	files["captain.rules"] = rules.Bytes()
	return files, nil
}

// Publish all rules together. A concurrent creator may win the rename, so
// verify the resulting directory before trusting a new or reused home.
func installRules(home string, files map[string][]byte) error {
	dir := filepath.Join(home, "rules")
	if !exists(dir) {
		tmp, err := os.MkdirTemp(home, ".rules-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(tmp, name), body, 0o600); err != nil {
				return err
			}
		}
		if err := os.Rename(tmp, dir); err != nil && !exists(dir) {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) != len(files) {
		return fmt.Errorf("unexpected files in Codex policy directory %s", dir)
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		want, ok := files[entry.Name()]
		if !ok || !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected Codex policy file %s", path)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(body, want) {
			return fmt.Errorf("isolated Codex policy file %s has changed", path)
		}
	}
	return nil
}
