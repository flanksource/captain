package database

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TranscriptAskState is what a host needs to notice that a run parked on an
// ask was answered from Captain's session UI, recorded with every transcript
// write so the host never reads message bodies. It is nil for a transcript
// with no asking StructuredOutput call.
type TranscriptAskState struct {
	// Asks are the assistant messages carrying a StructuredOutput call whose
	// input has endStatus "ask", in sequence order.
	Asks []TranscriptAsk `json:"asks"`
	// Replies are the user text messages after the first ask, each with the
	// facts of the messages between it and the next user text message.
	Replies []TranscriptReply `json:"replies,omitempty"`
}

type TranscriptAsk struct {
	Sequence   int64     `json:"sequence"`
	RecordedAt time.Time `json:"recordedAt"`
}

type TranscriptReply struct {
	MessageID  uuid.UUID `json:"messageId"`
	Sequence   int64     `json:"sequence"`
	RecordedAt time.Time `json:"recordedAt"`
	// Text is the message's text parts joined by blank lines.
	Text string `json:"text"`
	// LastRole, LastHasText and LastHasOutput describe the last message of the
	// segment: an assistant message with text or a StructuredOutput call means
	// the turn's reply was ingested.
	LastRole      string `json:"lastRole,omitempty"`
	LastHasText   bool   `json:"lastHasText,omitempty"`
	LastHasOutput bool   `json:"lastHasOutput,omitempty"`
	// Envelope is the input of the segment's last StructuredOutput call.
	Envelope json.RawMessage `json:"envelope,omitempty"`
	// FinalText is the text of the segment's last assistant message with text.
	FinalText string `json:"finalText,omitempty"`
}

type askPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	ToolName string          `json:"toolName"`
	Input    json.RawMessage `json:"input"`
}

func decodeAskParts(parts json.RawMessage) []askPart {
	var decoded []askPart
	_ = json.Unmarshal(parts, &decoded)
	return decoded
}

func joinedText(parts []askPart) string {
	var texts []string
	for _, part := range parts {
		if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n\n")
}

func structuredOutputs(parts []askPart) []json.RawMessage {
	var out []json.RawMessage
	for _, part := range parts {
		if part.Type == "dynamic-tool" && part.ToolName == "StructuredOutput" {
			out = append(out, part.Input)
		}
	}
	return out
}

func isAsk(input json.RawMessage) bool {
	var envelope struct {
		EndStatus string `json:"endStatus"`
	}
	return json.Unmarshal(input, &envelope) == nil && envelope.EndStatus == "ask"
}

func isObject(input json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(input))
	return strings.HasPrefix(trimmed, "{")
}

// transcriptAskStateOf derives the ask state from a sequence-ordered
// transcript, reading only provider messages (sequence >= 0).
func transcriptAskStateOf(records []transcriptRecord) *TranscriptAskState {
	var state TranscriptAskState
	type userText struct {
		index int
		text  string
	}
	var users []userText
	for i, record := range records {
		if record.Sequence < 0 {
			continue
		}
		parts := decodeAskParts(record.Parts)
		if record.Role == "assistant" {
			for _, input := range structuredOutputs(parts) {
				if isAsk(input) {
					state.Asks = append(state.Asks, TranscriptAsk{Sequence: record.Sequence, RecordedAt: record.RecordedAt})
					break
				}
			}
		}
		if record.Role == "user" {
			if text := joinedText(parts); text != "" {
				users = append(users, userText{index: i, text: text})
			}
		}
	}
	if len(state.Asks) == 0 {
		return nil
	}
	first := state.Asks[0].Sequence
	for n, user := range users {
		record := records[user.index]
		if record.Sequence <= first {
			continue
		}
		reply := TranscriptReply{MessageID: record.ID, Sequence: record.Sequence, RecordedAt: record.RecordedAt, Text: user.text}
		end := len(records)
		if n+1 < len(users) {
			end = users[n+1].index
		}
		for _, segment := range records[user.index+1 : end] {
			if segment.Sequence < 0 {
				continue
			}
			parts := decodeAskParts(segment.Parts)
			outputs := structuredOutputs(parts)
			text := joinedText(parts)
			reply.LastRole, reply.LastHasText, reply.LastHasOutput = segment.Role, text != "", len(outputs) > 0
			if segment.Role != "assistant" {
				continue
			}
			for _, input := range outputs {
				if isObject(input) {
					reply.Envelope = input
				}
			}
			if text != "" {
				reply.FinalText = text
			}
		}
		state.Replies = append(state.Replies, reply)
	}
	return &state
}

// GetTranscriptAskState returns the ask state recorded for a session, or nil.
func (db *DB) GetTranscriptAskState(ctx context.Context, sessionID uuid.UUID) (*TranscriptAskState, error) {
	if err := db.requireGorm(); err != nil {
		return nil, err
	}
	var row struct{ AskState []byte }
	if err := db.gorm.WithContext(ctx).Raw(
		`SELECT ask_state FROM captain_session_transcripts WHERE session_id = ?`, sessionID,
	).Scan(&row).Error; err != nil {
		return nil, fmt.Errorf("read transcript ask state of session %s: %w", sessionID, err)
	}
	raw := row.AskState
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var state TranscriptAskState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("decode transcript ask state of session %s: %w", sessionID, err)
	}
	return &state, nil
}
