package hook

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"regexp"
	"strings"

	"github.com/flanksource/captain/pkg/session/state"
)

// FormatMessages frames inbox messages for the agent. Each frame carries the
// message id, so transcript ingest can tell which messages the agent read.
func FormatMessages(messages []state.Message) string {
	var b strings.Builder
	for i, m := range messages {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, `<captain-message id="%s" from="%s"`, html.EscapeString(m.ID), html.EscapeString(m.From))
		if m.ReplyTo != "" {
			fmt.Fprintf(&b, ` reply-to="%s"`, html.EscapeString(m.ReplyTo))
		}
		fmt.Fprintf(&b, ">\n%s\n</captain-message>", m.Text)
	}
	return b.String()
}

var messageFrame = regexp.MustCompile(`<captain-message id="([^"]+)"`)

// MessageIDs are the ids of every framed message in text, in order.
func MessageIDs(text string) []string {
	var ids []string
	for _, match := range messageFrame.FindAllStringSubmatch(text, -1) {
		ids = append(ids, html.UnescapeString(match[1]))
	}
	return ids
}

// OutputLimit is Claude Code's cap on hook output delivered to the model
// (additionalContext, and stderr from an asyncRewake hook); past it the text is
// replaced by a file reference and a short preview.
const OutputLimit = 10000

// fitOutput keeps the oldest claimed messages whose frames fit OutputLimit and
// returns the rest to the queue for the next delivery. The first message always
// goes, so one oversized message cannot block the inbox.
func fitOutput(store state.Store, sessionID string, claimed []state.Message) ([]state.Message, error) {
	for n := 1; n < len(claimed); n++ {
		if len(FormatMessages(claimed[:n+1])) > OutputLimit {
			for _, overflow := range claimed[n:] {
				if err := store.Release(sessionID, overflow.ID); err != nil {
					return claimed[:n], err
				}
			}
			return claimed[:n], nil
		}
	}
	return claimed, nil
}

// contextEvents are the Claude hook events whose additionalContext output
// reaches the model, so they can carry queued messages into the conversation.
var contextEvents = map[string]bool{"UserPromptSubmit": true, "SessionStart": true}

// injectPending claims the session's queued messages and writes them as the
// hook's additionalContext. It writes nothing when none are queued.
func injectPending(store state.Store, ev Event, stdout io.Writer) error {
	if !contextEvents[ev.Event] {
		return nil
	}
	claimed, err := store.ClaimPending(ev.SessionID, state.ChannelHookContext)
	if err != nil || len(claimed) == 0 {
		return err
	}
	if claimed, err = fitOutput(store, ev.SessionID, claimed); err != nil {
		return err
	}
	output := map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": ev.Event, "additionalContext": FormatMessages(claimed),
	}}
	data, err := json.Marshal(output)
	if err != nil {
		return err
	}
	if _, err = stdout.Write(data); err != nil {
		return err
	}
	return markRead(store, ev.SessionID, claimed)
}

// markRead records messages a hook handed to Claude Code through a channel it
// documents as reaching the model: additionalContext, or asyncRewake stderr.
func markRead(store state.Store, sessionID string, messages []state.Message) error {
	for _, m := range messages {
		if err := store.MarkRead(sessionID, m.ID); err != nil {
			return err
		}
	}
	return nil
}
