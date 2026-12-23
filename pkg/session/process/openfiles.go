package process

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flanksource/captain/pkg/ai/history"
	clickyprocess "github.com/flanksource/clicky/process"
	"github.com/flanksource/commons/logger"
)

// codexRolloutIDPattern matches the trailing UUID in a codex rollout filename
// (rollout-<timestamp>-<uuid>.jsonl). The timestamp segment never forms a
// UUID group, so the first match is always the session id.
var codexRolloutIDPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

// OpenSessionFiles maps each pid to the claude and codex transcript files it
// holds open. It is best-effort enrichment: a pid that exited, or that this user
// may not inspect, has no entry, and neither has any on a platform that cannot
// list open files.
func OpenSessionFiles(pids []int) map[int][]string {
	held, err := clickyprocess.Descriptors(context.Background(), pids...)
	if err != nil && !errors.Is(err, errors.ErrUnsupported) {
		logger.Warnf("list open session files: %v", err)
	}
	files := make(map[int][]string)
	for pid, descriptors := range held {
		for _, descriptor := range descriptors {
			if source, _, _ := classifyOpenSessionFile(descriptor.Name); source != "" {
				files[pid] = append(files[pid], descriptor.Name)
			}
		}
	}
	return files
}

// classifyOpenSessionFile identifies a session transcript by path, returning its
// source ("claude"|"codex"), session/agent id, and kind ("root"|"subagent"|
// "codex"). A non-transcript path yields empty strings.
func classifyOpenSessionFile(path string) (source, id, kind string) {
	if !strings.HasSuffix(path, ".jsonl") {
		return "", "", ""
	}
	base := filepath.Base(path)
	if history.IsCodexSession(path) {
		return "codex", codexRolloutID(base), "codex"
	}
	if strings.Contains(path, "/projects/") {
		if strings.HasPrefix(base, "agent-") || strings.Contains(path, "/subagents/") {
			return "claude", claudeAgentID(base), "subagent"
		}
		return "claude", strings.TrimSuffix(base, ".jsonl"), "root"
	}
	return "", "", ""
}

// codexRolloutID extracts the session UUID from a codex rollout filename.
func codexRolloutID(base string) string {
	if m := codexRolloutIDPattern.FindString(base); m != "" {
		return m
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// claudeAgentID extracts the agent id from a sub-agent transcript filename
// ("agent-<id>.jsonl" → "<id>").
func claudeAgentID(base string) string {
	return strings.TrimPrefix(strings.TrimSuffix(base, ".jsonl"), "agent-")
}
