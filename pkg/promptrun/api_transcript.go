// Writes the transcript of an API-mode conversation, whose provider keeps none, as Claude Code
// writes its own: a recorded run's, and each API-mode call an environment makes that no recorder sees.
package promptrun

import (
	"errors"
	"fmt"
	"os"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/claude"
)

// apiTranscript is the transcript of one API-mode conversation, under captain's API transcript
// root and named by its session id.
type apiTranscript struct {
	log   *claude.SyntheticTranscript
	model string
	// failed records that the transcript already holds the error that ended the conversation.
	failed bool
}

// startAPITranscript opens the transcript of session sessionID, which ran in cwd on model and was
// offered tools. rewrite drops what the transcript holds first, for a conversation whose every
// turn is written again.
func startAPITranscript(sessionID, cwd, model string, tools []string, rewrite bool) (*apiTranscript, error) {
	path, err := history.APITranscriptPath(sessionID)
	if err != nil {
		return nil, err
	}
	if rewrite {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("write the transcript of session %s again: %w", sessionID, err)
		}
	}
	log, err := claude.CreateSyntheticTranscript(path, sessionID, cwd)
	if err != nil {
		return nil, err
	}
	if err := log.Start(model, tools); err != nil {
		return nil, errors.Join(err, log.Close())
	}
	return &apiTranscript{log: log, model: model}, nil
}

// write appends what one event exchanged with the model: a turn's message, or the error that
// ended the conversation.
func (t *apiTranscript) write(ev ai.Event) error {
	model := firstNonEmpty(ev.Model, t.model)
	switch ev.Kind {
	case ai.EventTurn:
		if ev.Message == nil {
			return fmt.Errorf("turn event carries no message")
		}
		return t.log.Append(model, *ev.Message, ev.Usage)
	case ai.EventError:
		t.failed = true
		return t.log.Fail(model, ev.Error)
	}
	return nil
}

// close ends the transcript. A conversation that failed without its stream saying why — a request
// refused before it was sent — has failure written here, so the transcript never ends without its
// cause.
func (t *apiTranscript) close(failure string) error {
	var err error
	if !t.failed && failure != "" {
		err = t.log.Fail(t.model, failure)
	}
	return errors.Join(err, t.log.Close())
}
