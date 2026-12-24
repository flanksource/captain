package codexhome

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
)

type Options struct {
	ReadOnly, SkipProject, SkipUser, SkipMemory, SkipSkills, SkipHooks bool
}

type Home struct {
	Path, SQLite string
	Options
}

type Request struct {
	Options
	Cwd    string
	Denies [][]string
}

func Prepare(req Request) (Home, error) {
	if req.Options == (Options{}) && len(req.Denies) == 0 {
		return Home{}, nil
	}
	if err := req.validateProject(); err != nil {
		return Home{}, err
	}
	user, err := UserHome()
	if err != nil {
		return Home{}, err
	}
	base, err := captainconfig.Home()
	if err != nil {
		return Home{}, err
	}
	var rules map[string][]byte
	if !req.ReadOnly {
		prefixes := slices.Clone(req.Denies)
		slices.SortFunc(prefixes, func(a, b []string) int { return slices.Compare(a, b) })
		rules, err = policyFiles(user, slices.CompactFunc(prefixes, slices.Equal[[]string]))
		if err != nil {
			return Home{}, err
		}
	}
	sqlite := os.Getenv("CODEX_SQLITE_HOME")
	if sqlite == "" {
		sqlite = user
	}
	if req.SkipMemory || req.ReadOnly {
		sqlite = ""
	}
	identity, err := json.Marshal([]any{1, user, sqlite, req.Options, rules})
	if err != nil {
		return Home{}, err
	}
	home := Home{Path: filepath.Join(base, "codex-homes", fmt.Sprintf("%x", sha256.Sum256(identity))), SQLite: sqlite, Options: req.Options}
	if home.SQLite == "" {
		home.SQLite = home.Path
	}
	if err := home.install(user, rules); err != nil {
		return Home{}, fmt.Errorf("prepare Codex home %s: %w", home.Path, err)
	}
	return home, nil
}

func (req Request) validateProject() error {
	if req.ReadOnly {
		if err := RequireNoProjectAllowRules(req.Cwd); err != nil {
			return err
		}
	}
	if req.SkipProject && req.Cwd != "" {
		for _, dir := range projectLayers(req.Cwd) {
			path := filepath.Join(dir, ".codex", "config.toml")
			if exists(path) {
				return fmt.Errorf("memory.skipProject: Codex app-server cannot ignore %s", path)
			}
		}
	}
	return nil
}

func (h Home) install(user string, rules map[string][]byte) error {
	if err := os.MkdirAll(h.Path, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(h.Path); err != nil || !info.IsDir() {
		return fmt.Errorf("expected managed directory %s", h.Path)
	}
	if h.ReadOnly {
		if exists(filepath.Join(h.Path, "rules")) {
			return fmt.Errorf("unexpected rules in read-only home")
		}
	} else if err := installRules(h.Path, rules); err != nil {
		return err
	}
	entries := []string{"auth.json"}
	if !h.SkipUser {
		entries = append(entries, "config.toml", "AGENTS.md")
	}
	if !h.SkipHooks && !h.ReadOnly {
		entries = append(entries, "hooks.json")
	}
	var dirs []string
	if !h.SkipSkills && !h.ReadOnly {
		dirs = append(dirs, "skills")
	}
	if !h.SkipMemory && !h.ReadOnly {
		dirs = append(dirs, "sessions", "archived_sessions", "memories")
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(user, dir), 0700); err != nil {
			return err
		}
	}
	_, err := linkHome(user, h.Path, append(entries, dirs...))
	return err
}

func managedSessions() ([]string, error) {
	base, err := captainconfig.Home()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(base, "codex-homes")
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != 64 || strings.Trim(entry.Name(), "0123456789abcdef") != "" {
			continue
		}
		path := filepath.Join(root, entry.Name(), "sessions")
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			roots = append(roots, path)
		}
	}
	return roots, nil
}
