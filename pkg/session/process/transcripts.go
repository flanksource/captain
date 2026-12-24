package process

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/codexhome"
)

type openTranscript struct {
	id   string
	kind string
	path string
	mod  time.Time
}

func (p *Identity) resolveClaudeSession(projectsDir string, ownOpens []openTranscript) error {
	if p.SessionID == "" && len(ownOpens) > 0 {
		for _, o := range ownOpens {
			id := o.id
			if o.kind == "subagent" {
				id = filepath.Base(filepath.Dir(filepath.Dir(o.path)))
			}
			if p.SessionID != "" && p.SessionID != id {
				p.SessionID, p.SessionFile = "", ""
				return nil
			}
			p.SessionID = id
			if o.kind == "root" {
				p.SessionFile = o.path
			}
		}
		p.Evidence = "open"
	}
	if p.SessionID != "" && p.SessionFile == "" {
		path, err := p.locateClaudeTranscript(projectsDir)
		if err != nil {
			return err
		}
		p.SessionFile = path
	} else if p.SessionID == "" && p.CWD != "" {
		files, err := claude.FindSessionFiles(projectsDir, p.CWD, false)
		if err != nil {
			return err
		}
		// A directory alone cannot distinguish concurrent sessions in one project.
		if len(files) == 1 && !strings.HasPrefix(filepath.Base(files[0]), "agent-") {
			info, err := os.Stat(files[0])
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if p.StartedAt != nil && info.ModTime().Before(*p.StartedAt) {
				return nil
			}
			p.Evidence = "project"
			p.SessionID, p.SessionFile = strings.TrimSuffix(filepath.Base(files[0]), ".jsonl"), files[0]
		}
	}
	collectAgentIDs(p, ownOpens)
	return nil
}

// locateClaudeTranscript finds the root transcript file for a session id,
// preferring one under the process's own cwd project, then any project.
func (p *Identity) locateClaudeTranscript(projectsDir string) (string, error) {
	if filepath.Base(p.SessionID) != p.SessionID || strings.ContainsAny(p.SessionID, "*?[\\") {
		return "", fmt.Errorf("invalid Claude session ID %q", p.SessionID)
	}
	matches, err := filepath.Glob(filepath.Join(projectsDir, "*", p.SessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return "", err
	}
	if p.CWD != "" {
		suffix := strings.ToLower(claude.NormalizePath(p.CWD))
		for _, m := range matches {
			if strings.HasSuffix(strings.ToLower(filepath.Base(filepath.Dir(m))), suffix) {
				return m, nil
			}
		}
	}
	return matches[0], nil
}

func collectAgentIDs(p *Identity, ownOpens []openTranscript) {
	seen := map[string]bool{p.SessionID: true}
	for _, o := range ownOpens {
		if p.Source == "claude" && (o.kind != "subagent" || filepath.Base(filepath.Dir(filepath.Dir(o.path))) != p.SessionID) {
			continue
		}
		if seen[o.id] {
			continue
		}
		seen[o.id] = true
		p.AgentIDs = append(p.AgentIDs, o.id)
		if p.LastActivity == nil || o.mod.After(*p.LastActivity) {
			p.LastActivity = &o.mod
		}
	}
}

func collectOpenTranscripts(source string, paths []string) []openTranscript {
	var opens []openTranscript
	for _, path := range paths {
		src, id, kind := classifyOpenSessionFile(path)
		if src != source || id == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		opens = append(opens, openTranscript{id: id, kind: kind, path: path, mod: info.ModTime()})
	}
	return opens
}

// filterClaudeOwnTranscripts keeps only transcripts under the project directory
// matching the process's cwd, dropping foreign inherited fds.
func filterClaudeOwnTranscripts(opens []openTranscript, cwd, projectsDir string) []openTranscript {
	projectName := claude.NormalizePath(cwd)
	kept := opens[:0]
	for _, o := range opens {
		if project := claudeProjectName(projectsDir, o); project != "" && (cwd == "" || strings.EqualFold(project, projectName)) {
			kept = append(kept, o)
		}
	}
	return kept
}

// claudeProjectName returns the <project> directory segment of a claude
// transcript path (~/.claude/projects/<project>/...).
func claudeProjectName(projectsDir string, o openTranscript) string {
	rel, err := filepath.Rel(projectsDir, o.path)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 2 && o.kind == "root" || len(parts) == 4 && parts[2] == "subagents" && o.kind == "subagent" {
		return parts[0]
	}
	return ""
}

func (p *Identity) resolveOpenCodex(opens []openTranscript) error {
	roots := []string{filepath.Join(p.Home, "sessions")}
	if p.Home == "" {
		var err error
		roots, err = codexhome.SessionRoots()
		if err != nil {
			return err
		}
	}
	var root openTranscript
	children := map[string][]openTranscript{}
	for _, o := range opens {
		if !slices.ContainsFunc(roots, func(dir string) bool {
			rel, err := filepath.Rel(dir, o.path)
			return err == nil && filepath.IsLocal(rel)
		}) {
			continue
		}
		meta, err := history.ReadCodexSessionMeta(o.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if meta == nil || meta.ID == "" {
			continue
		}
		o.id = meta.ID
		if meta.IsFork() {
			children[meta.ParentThreadID] = append(children[meta.ParentThreadID], o)
			continue
		}
		if p.SessionID != "" && p.SessionID != meta.ID {
			continue
		}
		if p.SessionID == "" && p.CWD != "" && meta.CWD != p.CWD {
			continue
		}
		if root.id != "" && root.id != o.id {
			return nil
		}
		root = o
	}
	if root.id != "" {
		if p.SessionID == "" {
			p.SessionID, p.Evidence = root.id, "open"
		}
		p.SessionFile = cmp.Or(p.SessionFile, root.path)
		collectAgentIDs(p, children[root.id])
	}
	return nil
}
