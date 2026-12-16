package clauderouter

import (
	"encoding/json"
	"fmt"
	"strings"
)

type object = map[string]any

type request struct {
	System   json.RawMessage
	Messages []struct {
		Role    string
		Content json.RawMessage
	}
	Tools []struct {
		Name, Description string
		Schema            json.RawMessage `json:"input_schema"`
	}
	ToolChoice struct {
		Type            string
		DisableParallel bool `json:"disable_parallel_tool_use"`
	} `json:"tool_choice"`
	Output struct {
		Effort string
		Format struct {
			Type   string
			Schema json.RawMessage
		}
	} `json:"output_config"`
	Stream    bool
	MaxTokens int      `json:"max_tokens"`
	TopP      *float64 `json:"top_p"`
	Stop      []string `json:"stop_sequences"`
}

type block struct {
	Type, Text, Name, ID string
	Input, Content       json.RawMessage
	ToolID               string `json:"tool_use_id"`
	IsError              bool   `json:"is_error"`
	Source               struct {
		Type, URL, Data string
		MediaType       string `json:"media_type"`
	}
}

func blocks(raw json.RawMessage) ([]block, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("missing message content")
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []block{{Type: "text", Text: s}}, nil
	}
	var parts []block
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, err
	}
	return parts, nil
}

func imagePart(b block) (object, error) {
	url := b.Source.URL
	switch b.Source.Type {
	case "base64":
		url = "data:" + b.Source.MediaType + ";base64," + b.Source.Data
	case "url":
	default:
		return nil, fmt.Errorf("unsupported image source %q", b.Source.Type)
	}
	return object{"type": "image_url", "image_url": object{"url": url}}, nil
}

func toolResult(b block) (object, []object, error) {
	var text []string
	var images []object
	if b.IsError {
		text = append(text, "Tool error:")
	}
	if len(b.Content) > 0 {
		parts, err := blocks(b.Content)
		if err != nil {
			return nil, nil, err
		}
		for _, part := range parts {
			switch part.Type {
			case "text":
				text = append(text, part.Text)
			case "image":
				img, err := imagePart(part)
				if err != nil {
					return nil, nil, err
				}
				images = append(images, img)
			case "tool_reference":
				return nil, nil, fmt.Errorf("deferred tools require Claude tool search to be disabled")
			default:
				return nil, nil, fmt.Errorf("unsupported tool result %q", part.Type)
			}
		}
	}
	return object{"role": "tool", "tool_call_id": b.ToolID, "content": strings.Join(text, "\n")}, images, nil
}

func messages(role string, raw json.RawMessage) ([]object, error) {
	parts, err := blocks(raw)
	if err != nil {
		return nil, err
	}
	var out, content, calls []object
	var text []string
	for _, b := range parts {
		switch b.Type {
		case "text":
			text = append(text, b.Text)
			content = append(content, object{"type": "text", "text": b.Text})
		case "image":
			img, err := imagePart(b)
			if err != nil {
				return nil, err
			}
			content = append(content, img)
		case "tool_use":
			calls = append(calls, object{"id": b.ID, "type": "function", "function": object{"name": b.Name, "arguments": string(b.Input)}})
		case "tool_result":
			result, images, err := toolResult(b)
			if err != nil {
				return nil, err
			}
			out = append(out, result)
			content = append(content, images...)
		case "thinking", "redacted_thinking": // Private Claude reasoning has no Chat Completions input equivalent.
		default:
			return nil, fmt.Errorf("unsupported %s block %q", role, b.Type)
		}
	}
	if len(content) > 0 || len(calls) > 0 {
		msg := object{"role": role, "content": strings.Join(text, "\n")}
		if len(content) > len(text) {
			msg["content"] = content
		}
		if len(calls) > 0 {
			msg["tool_calls"] = calls
		}
		out = append(out, msg)
	}
	return out, nil
}

func translate(req request, cfg Config) ([]byte, error) {
	var history []object
	if len(req.System) > 0 {
		system, err := messages("system", req.System)
		if err != nil {
			return nil, err
		}
		history = append(history, system...)
	}
	if len(req.Messages) == 0 {
		return nil, fmt.Errorf("messages required")
	}
	for _, m := range req.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			return nil, fmt.Errorf("invalid message role %q", m.Role)
		}
		msgs, err := messages(m.Role, m.Content)
		if err != nil {
			return nil, err
		}
		history = append(history, msgs...)
	}
	body := object{"model": cfg.Model, "messages": history, "stream": req.Stream}
	if err := parameters(body, req, cfg); err != nil {
		return nil, err
	}
	return json.Marshal(body)
}

func parameters(body object, req request, cfg Config) error {
	effort := cfg.Effort
	if effort == "" {
		effort = req.Output.Effort
	}
	switch effort {
	case "": // Savant defaults to high.
	case "low", "high", "max":
		body["reasoning_effort"] = effort
	default:
		return fmt.Errorf("unsupported Savant effort %q", effort)
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if len(req.Stop) > 0 {
		body["stop"] = req.Stop
	}
	if f := req.Output.Format; f.Type != "" {
		if f.Type != "json_schema" {
			return fmt.Errorf("unsupported output format %q", f.Type)
		}
		body["response_format"] = object{"type": "json_schema", "json_schema": object{"name": "result", "schema": f.Schema, "strict": true}}
	}
	switch req.ToolChoice.Type {
	case "":
	case "auto", "none":
		body["tool_choice"] = req.ToolChoice.Type
	default:
		return fmt.Errorf("SubQ only supports auto or none tool choice, got %q", req.ToolChoice.Type)
	}
	if req.ToolChoice.DisableParallel {
		return fmt.Errorf("SubQ cannot enforce serial tool calls")
	}
	var tools []object
	for _, t := range req.Tools {
		if t.Name == "" || len(t.Schema) == 0 {
			return fmt.Errorf("SubQ requires a function schema for tool %q", t.Name)
		}
		tools = append(tools, object{"type": "function", "function": object{"name": t.Name, "description": t.Description, "parameters": t.Schema}})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	return nil
}
