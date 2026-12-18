package clauderouter

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

type usage struct {
	Input   int `json:"prompt_tokens"`
	Output  int `json:"completion_tokens"`
	Details struct {
		Cached int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (u usage) counts() object {
	return object{"input_tokens": u.Input - u.Details.Cached, "cache_read_input_tokens": u.Details.Cached, "output_tokens": u.Output}
}

type call struct {
	Index    int
	ID       string
	Function struct{ Name, Arguments string }
}
type pendingCall struct {
	call
	arguments strings.Builder
}

type delta struct {
	Content string
	Calls   []call `json:"tool_calls"`
}
type completion struct {
	Choices []struct {
		Message, Delta delta
		Finish         string `json:"finish_reason"`
	}
	Usage *usage
	Error *json.RawMessage
}

func stopReason(s string) (string, error) {
	switch s {
	case "stop":
		return "end_turn", nil
	case "tool_calls":
		return "tool_use", nil
	case "length":
		return "max_tokens", nil
	default:
		return "", fmt.Errorf("unexpected SubQ finish reason %q", s)
	}
}

func message(model string) object {
	return object{"id": "msg_" + rand.Text(), "type": "message", "model": model, "role": "assistant", "content": []object{}, "stop_reason": nil, "stop_sequence": nil, "usage": usage{}.counts()}
}

func (c call) block() (object, error) {
	args := json.RawMessage(c.Function.Arguments)
	if c.ID == "" || c.Function.Name == "" || !json.Valid(args) || !strings.HasPrefix(strings.TrimSpace(string(args)), "{") {
		return nil, fmt.Errorf("invalid SubQ tool call at index %d", c.Index)
	}
	return object{"type": "tool_use", "id": c.ID, "name": c.Function.Name, "input": args}, nil
}

func response(r io.Reader, model string) (object, error) {
	var result completion
	if err := json.NewDecoder(r).Decode(&result); err != nil {
		return nil, err
	}
	if len(result.Choices) != 1 || result.Error != nil {
		return nil, fmt.Errorf("expected one SubQ completion")
	}
	choice := result.Choices[0]
	reason, err := stopReason(choice.Finish)
	if err != nil {
		return nil, err
	}
	msg := message(model)
	var content = []object{}
	if choice.Message.Content != "" {
		content = append(content, object{"type": "text", "text": choice.Message.Content})
	}
	for _, c := range choice.Message.Calls {
		b, err := c.block()
		if err != nil {
			return nil, err
		}
		content = append(content, b)
	}
	msg["content"] = content
	msg["stop_reason"] = reason
	if result.Usage != nil {
		msg["usage"] = result.Usage.counts()
	}
	return msg, nil
}

type events struct {
	w      http.ResponseWriter
	text   bool
	calls  map[int]*pendingCall
	finish string
	usage  *usage
}

func (s *events) emit(name string, data object) error {
	data["type"] = name
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, raw); err != nil {
		return err
	}
	return http.NewResponseController(s.w).Flush()
}

func (s *events) chunk(raw string) error {
	var part completion
	if err := json.Unmarshal([]byte(raw), &part); err != nil {
		return err
	}
	if part.Error != nil {
		return fmt.Errorf("upstream stream error")
	}
	if part.Usage != nil {
		s.usage = part.Usage
	}
	for _, choice := range part.Choices {
		if choice.Finish != "" {
			s.finish = choice.Finish
		}
		if text := choice.Delta.Content; text != "" {
			if !s.text {
				if err := s.emit("content_block_start", object{"index": 0, "content_block": object{"type": "text", "text": ""}}); err != nil {
					return err
				}
				s.text = true
			}
			if err := s.emit("content_block_delta", object{"index": 0, "delta": object{"type": "text_delta", "text": text}}); err != nil {
				return err
			}
		}
		// Parallel tool calls can interleave. Claude requires contiguous blocks.
		for _, fragment := range choice.Delta.Calls {
			c := s.calls[fragment.Index]
			if c == nil {
				c = &pendingCall{call: call{Index: fragment.Index}}
				s.calls[fragment.Index] = c
			}
			if fragment.ID != "" {
				c.ID = fragment.ID
			}
			c.Function.Name += fragment.Function.Name
			c.arguments.WriteString(fragment.Function.Arguments)
		}
	}
	return nil
}

func (s *events) end() error {
	reason, err := stopReason(s.finish)
	if err != nil {
		return err
	}
	index := 0
	if s.text {
		if err := s.emit("content_block_stop", object{"index": index}); err != nil {
			return err
		}
		index++
	}
	var indexes []int
	for i := range s.calls {
		indexes = append(indexes, i)
	}
	slices.Sort(indexes)
	for _, i := range indexes {
		c := s.calls[i]
		c.Function.Arguments = c.arguments.String()
		block, err := c.block()
		if err != nil {
			return err
		}
		block["input"] = object{}
		if err = s.emit("content_block_start", object{"index": index, "content_block": block}); err != nil {
			return err
		}
		if err = s.emit("content_block_delta", object{"index": index, "delta": object{"type": "input_json_delta", "partial_json": c.Function.Arguments}}); err != nil {
			return err
		}
		if err = s.emit("content_block_stop", object{"index": index}); err != nil {
			return err
		}
		index++
	}
	data := object{"delta": object{"stop_reason": reason, "stop_sequence": nil}}
	if s.usage != nil {
		data["usage"] = s.usage.counts()
	}
	if err = s.emit("message_delta", data); err != nil {
		return err
	}
	return s.emit("message_stop", object{})
}

func stream(w http.ResponseWriter, r io.Reader, model string) error {
	w.Header().Set("Content-Type", "text/event-stream")
	s := events{w: w, calls: make(map[int]*pendingCall)}
	if err := s.emit("message_start", object{"message": message(model)}); err != nil {
		return err
	}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, 32<<20)
	for scanner.Scan() {
		raw, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "[DONE]" {
			return s.end()
		}
		if err := s.chunk(raw); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}
