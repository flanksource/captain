package history

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// APITranscriptRoot is the directory Captain writes API-mode run transcripts
// into. It is Captain's own, not ~/.claude/projects: a transcript written there
// would surface as a Claude Code session in Claude Code's own resume history.
func APITranscriptRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve API transcript root: %w", err)
	}
	return filepath.Join(home, ".captain", "transcripts", "api"), nil
}

// AmpTranscriptRoot is the directory Captain mirrors Amp orb threads into.
func AmpTranscriptRoot() (string, error) {
	root, err := APITranscriptRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(root), "amp"), nil
}

// AmpTranscriptPath is the mirrored transcript of one Amp thread.
func AmpTranscriptPath(threadID string) (string, error) {
	threadID = strings.TrimSpace(threadID)
	if !strings.HasPrefix(threadID, "T-") || threadID != filepath.Base(threadID) {
		return "", fmt.Errorf("invalid Amp thread id %q", threadID)
	}
	root, err := AmpTranscriptRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, threadID+".jsonl"), nil
}

// APITranscriptPath is the transcript file of one API-mode session.
func APITranscriptPath(sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID != filepath.Base(sessionID) || strings.HasPrefix(sessionID, ".") {
		return "", fmt.Errorf("invalid API transcript session id %q", sessionID)
	}
	root, err := APITranscriptRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, sessionID+".jsonl"), nil
}
