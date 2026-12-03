package query

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/google/uuid"
)

var ErrHistoryUnavailable = errors.New("provider history unavailable")

func (q *Loader) recoverMessages(
	ctx context.Context,
	overview database.SessionOverview,
	turns []database.SessionTurn,
	cached []session.Message,
) ([]session.Message, error) {
	if !needsProviderHistory(overview, turns, cached) {
		return cached, nil
	}
	providerID := stringValue(overview.ProviderSessionID)
	if providerID == "" {
		return nil, fmt.Errorf("%w: terminal chat session %s has no provider session ID", ErrHistoryUnavailable, overview.ID)
	}
	transcript, err := q.transcriptSession(ctx, overview)
	if err != nil {
		return nil, err
	}
	source, path, err := locateProviderHistory(providerHistorySource(overview, transcript), providerID, transcript)
	if err != nil {
		return nil, fmt.Errorf("%w for %s: %v", ErrHistoryUnavailable, providerID, err)
	}
	recovered, err := parseProviderHistory(source, path, providerID)
	if err != nil {
		return nil, fmt.Errorf("%w for %s: %v", ErrHistoryUnavailable, providerID, err)
	}
	if transcript == nil {
		transcript, err = q.db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: source, Provider: providerForHistorySource(source, overview), HostID: overview.HostID,
			ParentSessionID: &overview.ID, ParentRelation: database.SessionParentRelationTranscript,
			Path: path, CWD: stringValue(overview.CWD),
		})
		if err != nil {
			return nil, fmt.Errorf("bind recovered provider history: %w", err)
		}
	}
	if err := q.registerRecoveredSource(ctx, transcript.ID, source, providerID, path); err != nil {
		return nil, err
	}
	providerMessages, _ := recovered.ToUIMessages()
	return mergeRecoveredMessages(cached, providerMessages, recovered.Turns, turns), nil
}

// transcriptSession is the row that holds the session's provider transcript:
// the session itself when a monitor ingested it from that transcript, else its
// transcript child; nil when it has neither yet.
func (q *Loader) transcriptSession(ctx context.Context, overview database.SessionOverview) (*database.Session, error) {
	if api.IsTranscriptSource(overview.Source) {
		return q.db.GetSession(ctx, overview.ID)
	}
	transcript, err := q.db.GetTranscriptSession(ctx, overview.ID)
	if errors.Is(err, database.ErrSessionNotFound) {
		return nil, nil
	}
	return transcript, err
}

func needsProviderHistory(overview database.SessionOverview, turns []database.SessionTurn, messages []session.Message) bool {
	if stringValue(overview.ProviderSessionID) == "" {
		return false
	}
	switch database.SessionLifecycleStatus(overview.LifecycleStatus) {
	case database.SessionLifecycleSucceeded, database.SessionLifecycleFailed,
		database.SessionLifecycleCancelled, database.SessionLifecycleInterrupted:
	default:
		return false
	}
	if len(turns) == 0 {
		return false
	}
	userByTurn := make(map[string]bool, len(turns))
	assistantByTurn := make(map[string]bool, len(turns))
	for _, message := range messages {
		switch message.Role {
		case "user":
			userByTurn[message.TurnID] = true
		case "assistant":
			assistantByTurn[message.TurnID] = true
		}
	}
	for _, turn := range turns {
		turnID := turn.ID.String()
		if turn.Status != string(database.TurnStatusOpen) && userByTurn[turnID] && !assistantByTurn[turnID] {
			return true
		}
	}
	return false
}

func providerHistorySource(overview database.SessionOverview, transcript *database.Session) string {
	if transcript != nil && api.IsTranscriptSource(transcript.Source) {
		return transcript.Source
	}
	// Which transcript a run leaves is a property of the provider family and of
	// running locally at all — every local Claude mode writes a `claude`
	// transcript, and an API-mode run the one Captain writes for it.
	if overview.ModelProvider == nil || overview.ModelMode == nil {
		return ""
	}
	if api.RuntimeMode(*overview.ModelMode) == api.ModeAPI {
		return api.TranscriptSourceAPI
	}
	provider, known := api.ProviderByName(*overview.ModelProvider)
	if !known || (provider != api.Anthropic && provider != api.OpenAI) {
		return ""
	}
	return provider.AgentName
}

// locateProviderHistory finds the transcript of providerID and the source it
// is written in. With no known source it searches both Claude and Codex history,
// and the history it is found in names the source.
func locateProviderHistory(source, providerID string, transcript *database.Session) (string, string, error) {
	if source != "" && transcript != nil && strings.TrimSpace(transcript.Path) != "" {
		if _, err := os.Stat(transcript.Path); err == nil {
			return source, transcript.Path, nil
		}
	}
	var path string
	var err error
	switch source {
	case api.TranscriptSourceClaude:
		path, err = history.FindSessionFile(providerID)
	case api.TranscriptSourceAPI:
		path, err = history.APITranscriptPath(providerID)
	case api.TranscriptSourceAmp:
		path, err = history.AmpTranscriptPath(providerID)
	case api.TranscriptSourceCodex:
		path, err = findCodexHistory(providerID)
	case "":
		return searchProviderHistory(providerID)
	default:
		err = fmt.Errorf("unsupported provider history source %q", source)
	}
	return source, path, err
}

func searchProviderHistory(providerID string) (string, string, error) {
	claudePath, claudeErr := history.FindSessionFile(providerID)
	codexPath, codexErr := findCodexHistory(providerID)
	switch {
	case claudeErr == nil && codexErr == nil:
		return "", "", fmt.Errorf("provider session %s exists in both Claude (%s) and Codex (%s) history", providerID, claudePath, codexPath)
	case claudeErr == nil:
		return api.TranscriptSourceClaude, claudePath, nil
	case codexErr == nil:
		return api.TranscriptSourceCodex, codexPath, nil
	default:
		return "", "", errors.Join(claudeErr, codexErr)
	}
}

func findCodexHistory(providerID string) (string, error) {
	files, err := history.FindCodexSessionFiles()
	if err != nil {
		return "", err
	}
	for _, path := range files {
		if !strings.Contains(filepath.Base(path), providerID) {
			continue
		}
		info, readErr := history.ReadCodexSessionMeta(path)
		if readErr == nil && info != nil && info.ID == providerID {
			return path, nil
		}
	}
	return "", fmt.Errorf("codex session %s was not found", providerID)
}

func parseProviderHistory(source, path, providerID string) (*session.Session, error) {
	switch api.FormatOf(source) {
	case api.FormatClaude:
		recovered, info, err := session.BuildTranscriptFile(path)
		if err != nil {
			return nil, err
		}
		if info.RootSessionID != providerID {
			return nil, fmt.Errorf("%s transcript identifies %s", source, info.RootSessionID)
		}
		return recovered, nil
	case api.FormatCodex:
		recovered, err := session.BuildCodexFile(path)
		if err != nil {
			return nil, err
		}
		if recovered.ID != providerID {
			return nil, fmt.Errorf("codex transcript identifies %s", recovered.ID)
		}
		return recovered, nil
	default:
		return nil, fmt.Errorf("cannot parse provider history of source %q at %s", source, path)
	}
}

// registerRecoveredSource binds the transcript for the monitor to ingest. The
// recovered messages are served from the parse, not persisted, so the ingest
// cursor must stay where the ingestor left it: advancing it to the file's size
// would make the monitor skip bytes the store never held.
func (q *Loader) registerRecoveredSource(
	ctx context.Context,
	sessionID uuid.UUID,
	source, providerID, path string,
) error {
	return q.db.RegisterTranscriptSource(ctx, sessionID, source, path, providerID)
}

// providerForHistorySource names the provider a recovered transcript row
// belongs to. An API transcript is written by Captain for any provider, so its
// provider comes from the run's model rather than the source.
func providerForHistorySource(source string, overview database.SessionOverview) string {
	switch {
	case (source == api.TranscriptSourceAPI || source == api.TranscriptSourceAmp) && overview.ModelProvider != nil:
		return *overview.ModelProvider
	case source == "claude":
		return "anthropic"
	default:
		return "openai"
	}
}

func mergeRecoveredMessages(
	cached, recovered []session.Message,
	recoveredTurns []session.Turn,
	turns []database.SessionTurn,
) []session.Message {
	targetTurnByRecoveredID := make(map[string]string, len(recoveredTurns))
	targetTurnByMessage := make(map[string]string)
	for index, turn := range recoveredTurns {
		if index >= len(turns) {
			break
		}
		target := turns[index].ID.String()
		targetTurnByRecoveredID[turn.ID] = target
		for _, messageID := range turn.MessageIDs {
			targetTurnByMessage[messageID] = target
		}
	}
	used := make([]bool, len(cached))
	merged := make([]session.Message, 0, len(cached)+len(recovered))
	for _, message := range recovered {
		target := targetTurnByMessage[message.ID]
		if target == "" {
			target = targetTurnByRecoveredID[message.TurnID]
		}
		if target != "" {
			message.TurnID = target
		}
		for index := range cached {
			if !used[index] && cached[index].Role == message.Role && cached[index].TurnID == message.TurnID {
				message, used[index] = cached[index], true
				break
			}
		}
		merged = append(merged, message)
	}
	for index, message := range cached {
		if !used[index] {
			merged = append(merged, message)
		}
	}
	return merged
}
