package amp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/flanksource/captain/pkg/claude"
	"github.com/google/uuid"
)

// lineNamespace derives each transcript line's uuid from its thread and
// message, so rewriting a thread's transcript keeps its lines' identities.
var lineNamespace = uuid.MustParse("6f1c3c2e-6b1a-4d0e-9a39-2f0c5b7f4a11")

// Transcript renders a thread in Claude Code's transcript format, which
// Captain's Claude parser, ingest and viewer read. Amp keeps no local log of an
// orb thread, so Captain mirrors it from the API into one.
func Transcript(thread Thread, messages []Message) ([]byte, error) {
	var out bytes.Buffer
	if thread.Title != "" {
		if err := writeLine(&out, map[string]any{"type": claude.CustomTitleEvent, "customTitle": thread.Title, "sessionId": thread.ID}); err != nil {
			return nil, err
		}
	}
	parent := ""
	for _, message := range messages {
		content := make([]claude.ContentBlock, 0, len(message.Content))
		for _, block := range message.Content {
			if converted, ok := claudeBlock(block); ok {
				content = append(content, converted)
			}
		}
		if len(content) == 0 || (message.Role != "user" && message.Role != "assistant") {
			continue
		}
		timestamp := message.CreatedAt
		if timestamp.IsZero() {
			timestamp = thread.CreatedAt
		}
		line := transcriptLine{
			Type: message.Role, UUID: uuid.NewSHA1(lineNamespace, []byte(thread.ID+"/"+message.IDString())).String(),
			ParentUUID: parent, SessionID: thread.ID, Timestamp: timestamp.UTC().Format(time.RFC3339Nano),
			Message: transcriptMessage{Role: message.Role, Content: content},
		}
		if message.Role == "assistant" {
			line.Message.ID = "msg_" + thread.ID + "_" + message.IDString()
			line.Message.StopReason = stopReason(message)
			if message.Usage != nil {
				line.Message.Model = message.Usage.Model
				line.Message.Usage = &claude.Usage{
					InputTokens: message.Usage.InputTokens, OutputTokens: message.Usage.OutputTokens,
					CacheReadInputTokens:     message.Usage.CacheReadInputTokens,
					CacheCreationInputTokens: message.Usage.CacheCreationInputTokens,
				}
			}
		}
		if err := writeLine(&out, line); err != nil {
			return nil, err
		}
		parent = line.UUID
	}
	return out.Bytes(), nil
}

type transcriptLine struct {
	Type       string            `json:"type"`
	UUID       string            `json:"uuid"`
	ParentUUID string            `json:"parentUuid,omitempty"`
	SessionID  string            `json:"sessionId"`
	Timestamp  string            `json:"timestamp"`
	Message    transcriptMessage `json:"message"`
}

type transcriptMessage struct {
	ID      string                `json:"id,omitempty"`
	Model   string                `json:"model,omitempty"`
	Role    string                `json:"role"`
	Content []claude.ContentBlock `json:"content"`
	Usage   *claude.Usage         `json:"usage,omitempty"`
	// StopReason ends a turn unless it is tool_use.
	StopReason string `json:"stop_reason,omitempty"`
}

func writeLine(out *bytes.Buffer, line any) error {
	data, err := json.Marshal(line)
	if err != nil {
		return fmt.Errorf("amp transcript: %w", err)
	}
	out.Write(data)
	out.WriteByte('\n')
	return nil
}

func claudeBlock(block Block) (claude.ContentBlock, bool) {
	switch block.Type {
	case "text":
		return claude.ContentBlock{Type: claude.ContentTypeText, Text: block.Text}, block.Text != ""
	case "thinking":
		return claude.ContentBlock{Type: claude.ContentTypeThinking, Thinking: block.Thinking, Signature: block.Signature}, block.Thinking != ""
	case "image":
		if block.Source == nil || block.Source.URL == "" {
			return claude.ContentBlock{}, false
		}
		return claude.ContentBlock{Type: claude.ContentTypeText, Text: "[image " + block.Source.URL + "]"}, true
	case "tool_use":
		input := block.Input
		if len(input) == 0 {
			input = json.RawMessage(`{}`)
		}
		return claude.ContentBlock{Type: claude.ContentTypeToolUse, ID: block.ID, Name: block.Name, Input: input}, true
	case "tool_result":
		text, isError := toolResultText(block.Run)
		content, _ := json.Marshal(text)
		return claude.ContentBlock{Type: claude.ContentTypeToolResult, ToolUseID: block.ToolUseID, Content: content, IsError: isError}, true
	default:
		return claude.ContentBlock{}, false
	}
}

// toolResultText is what the agent read back from a tool: the output of a
// command-like result, a string result as is, and any other result as JSON.
func toolResultText(run *ToolRun) (string, bool) {
	if run == nil {
		return "", false
	}
	if run.Error != nil && run.Error.Message != "" {
		return run.Error.Message, true
	}
	isError := run.Status == "error"
	var text string
	if json.Unmarshal(run.Result, &text) == nil {
		return text, isError
	}
	var command struct {
		Output *string `json:"output"`
	}
	if json.Unmarshal(run.Result, &command) == nil && command.Output != nil {
		return *command.Output, isError
	}
	if len(run.Result) == 0 || string(run.Result) == "null" {
		return run.Status, isError
	}
	return string(run.Result), isError
}

// stopReason is the assistant message's recorded stop reason. The API omits
// it, so a reply that calls no tool is taken to end its turn, as end_turn
// does in the transcripts `amp threads export` writes.
func stopReason(message Message) string {
	if message.State != nil && message.State.StopReason != "" {
		return message.State.StopReason
	}
	for _, block := range message.Content {
		if block.Type == "tool_use" {
			return "tool_use"
		}
	}
	return "end_turn"
}
