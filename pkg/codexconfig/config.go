// Package codexconfig manages the notify entry in codex's user configuration
// at ~/.codex/config.toml. Codex supports exactly one notify program, so the
// package only ever installs, updates or removes a captain-owned entry and
// never touches a foreign notifier. Edits are line-level to preserve the user's
// comments and formatting; go-toml is used for validation and detection only.
package codexconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/session/hook"
	toml "github.com/pelletier/go-toml/v2"
)

// pathOverride lets tests redirect Path() to a temp directory without touching
// $HOME. Empty string means "use os.UserHomeDir".
var pathOverride string

// SetPathForTesting redirects Path() to the given absolute file path. Tests
// must call it with t.Cleanup(func() { SetPathForTesting("") }).
func SetPathForTesting(p string) { pathOverride = p }

// Path returns the absolute path to codex's user config file.
func Path() (string, error) {
	if pathOverride != "" {
		return pathOverride, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".codex", "config.toml"), nil
}

// IsCaptainNotify reports whether a notify argv is captain's hook receiver,
// regardless of where the binary lives: captain-hook's `codex notify`, or the
// `captain hook monitor notify` entry earlier installs wrote.
func IsCaptainNotify(argv []string) bool {
	if len(argv) >= 3 && filepath.Base(argv[0]) == hook.Binary && argv[1] == "codex" && argv[2] == "notify" {
		return true
	}
	return len(argv) >= 4 && argv[1] == "hook" && argv[2] == "monitor" && argv[3] == "notify"
}

// NotifyAction is what SetNotify did to the config file.
type NotifyAction string

const (
	NotifyCreated   NotifyAction = "created"
	NotifyInstalled NotifyAction = "installed"
	NotifyUpdated   NotifyAction = "updated"
	NotifyUnchanged NotifyAction = "unchanged"
	NotifyRemoved   NotifyAction = "removed"
	// NotifyForeign is a notify program that is not captain's, left alone.
	NotifyForeign NotifyAction = "foreign"
)

// NotifyChange is the config file SetNotify wrote and what it did there.
type NotifyChange struct {
	Path   string
	Action NotifyAction
	// Current is the foreign notify argv left in place (NotifyForeign).
	Current []string
}

// SetNotify installs argv as codex's notify program, preserving the rest of
// the file byte-for-byte. It fails loudly on unparseable TOML, on a notify
// value that does not sit on a single line. Codex has one notify slot and a
// foreign (non-captain) notifier wins: it is left in place and reported as
// NotifyForeign with its argv.
func SetNotify(argv []string) (NotifyChange, error) {
	if !IsCaptainNotify(argv) {
		return NotifyChange{}, fmt.Errorf("refusing to install non-captain notify argv %v", argv)
	}
	path, err := Path()
	if err != nil {
		return NotifyChange{}, err
	}
	line, err := notifyLine(argv)
	if err != nil {
		return NotifyChange{}, err
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return NotifyChange{}, fmt.Errorf("ensure %s: %w", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(line+"\n"), 0o644); err != nil {
			return NotifyChange{}, fmt.Errorf("write %s: %w", path, err)
		}
		return NotifyChange{Path: path, Action: NotifyCreated}, nil
	}
	if err != nil {
		return NotifyChange{}, fmt.Errorf("read %s: %w", path, err)
	}

	var config struct {
		Notify []string `toml:"notify"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return NotifyChange{}, fmt.Errorf("parse %s: %w (fix the file before installing the captain notify hook)", path, err)
	}

	if config.Notify == nil {
		updated := insertTopLevelLine(string(data), line)
		if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
			return NotifyChange{}, fmt.Errorf("write %s: %w", path, err)
		}
		return NotifyChange{Path: path, Action: NotifyInstalled}, nil
	}
	if !IsCaptainNotify(config.Notify) {
		return NotifyChange{Path: path, Action: NotifyForeign, Current: config.Notify}, nil
	}

	updated, err := replaceNotifyLine(string(data), line)
	if err != nil {
		return NotifyChange{}, fmt.Errorf("%s: %w", path, err)
	}
	if updated == string(data) {
		return NotifyChange{Path: path, Action: NotifyUnchanged}, nil
	}
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		return NotifyChange{}, fmt.Errorf("write %s: %w", path, err)
	}
	return NotifyChange{Path: path, Action: NotifyUpdated}, nil
}

// notifyLine renders `notify = ["…", …]`. A JSON string array is valid TOML.
func notifyLine(argv []string) (string, error) {
	value, err := json.Marshal(argv)
	if err != nil {
		return "", fmt.Errorf("encode notify argv: %w", err)
	}
	return "notify = " + string(value), nil
}

// insertTopLevelLine adds a top-level assignment: TOML requires top-level keys
// to precede the first table header, so the line goes right above it (or at
// the end of a table-free file).
func insertTopLevelLine(content, line string) string {
	lines := strings.Split(content, "\n")
	for i, existing := range lines {
		if strings.HasPrefix(strings.TrimSpace(existing), "[") {
			lines = append(lines[:i], append([]string{line, ""}, lines[i:]...)...)
			return strings.Join(lines, "\n")
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + line + "\n"
}

// ReadNotify returns codex's config path and its notify argv, nil when the
// file or the key is absent.
func ReadNotify() (string, []string, error) {
	path, err := Path()
	if err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", path, err)
	}
	var config struct {
		Notify []string `toml:"notify"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return "", nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return path, config.Notify, nil
}

// RemoveNotify removes captain's notify program from codex's config,
// preserving the rest of the file byte-for-byte. A notify program that is not
// captain's is left in place and reported as NotifyForeign.
func RemoveNotify() (NotifyChange, error) {
	path, err := Path()
	if err != nil {
		return NotifyChange{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return NotifyChange{Path: path, Action: NotifyUnchanged}, nil
	}
	if err != nil {
		return NotifyChange{}, fmt.Errorf("read %s: %w", path, err)
	}
	var config struct {
		Notify []string `toml:"notify"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		return NotifyChange{}, fmt.Errorf("parse %s: %w (fix the file before removing the captain notify hook)", path, err)
	}
	switch {
	case config.Notify == nil:
		return NotifyChange{Path: path, Action: NotifyUnchanged}, nil
	case !IsCaptainNotify(config.Notify):
		return NotifyChange{Path: path, Action: NotifyForeign, Current: config.Notify}, nil
	}
	lines := strings.Split(string(data), "\n")
	i, err := notifyLineIndex(lines)
	if err != nil {
		return NotifyChange{}, fmt.Errorf("%s: %w", path, err)
	}
	lines = append(lines[:i], lines[i+1:]...)
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		return NotifyChange{}, fmt.Errorf("write %s: %w", path, err)
	}
	return NotifyChange{Path: path, Action: NotifyRemoved}, nil
}

// replaceNotifyLine swaps the existing top-level notify assignment for the new
// line. The assignment must sit on a single line: TOML allows multiline
// arrays, and rewriting one line-by-line would corrupt the file.
func replaceNotifyLine(content, line string) (string, error) {
	lines := strings.Split(content, "\n")
	i, err := notifyLineIndex(lines)
	if err != nil {
		return "", err
	}
	lines[i] = line
	return strings.Join(lines, "\n"), nil
}

// notifyLineIndex finds the single-line top-level notify assignment.
func notifyLineIndex(lines []string) (int, error) {
	for i, existing := range lines {
		trimmed := strings.TrimSpace(existing)
		if strings.HasPrefix(trimmed, "[") {
			break // notify was parsed at top level but its assignment wasn't found above the first table
		}
		if !strings.HasPrefix(trimmed, "notify") {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "notify"))
		if !strings.HasPrefix(rest, "=") {
			continue
		}
		var single struct {
			Notify []string `toml:"notify"`
		}
		if err := toml.Unmarshal([]byte(trimmed), &single); err != nil || single.Notify == nil {
			return 0, fmt.Errorf("notify assignment spans multiple lines; update it manually")
		}
		return i, nil
	}
	return 0, fmt.Errorf("notify assignment not found on a single top-level line; update it manually")
}
