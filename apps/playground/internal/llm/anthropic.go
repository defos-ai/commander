package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
)

func (c *Client) anthropic(ctx context.Context, system string, history []Message, tools []Tool, delta func(string)) (Message, error) {
	messages := anthropicMessages(history)
	functions := make([]any, 0, len(tools))
	for _, tool := range tools {
		functions = append(functions, map[string]any{"name": tool.Name, "description": tool.Description, "input_schema": tool.Schema})
	}
	body := map[string]any{"model": c.config.Model, "system": system, "messages": messages, "stream": true, "max_tokens": 4096}
	if len(functions) != 0 {
		body["tools"] = functions
	}
	response, err := c.request(ctx, http.MethodPost, "/messages", body)
	if err != nil {
		return Message{}, err
	}
	defer response.Body.Close()
	state := &anthropicStream{client: c, delta: delta, blocks: map[int]map[string]any{}, arguments: map[int]string{}}
	err = stream(response.Body, state.handle)
	if err != nil {
		return Message{}, err
	}
	if !state.finished {
		return Message{}, errors.New("model stream ended before completion; no tool calls were executed")
	}
	if state.stopReason == "max_tokens" {
		return Message{}, errors.New("model response reached its output limit")
	}
	return state.result()
}

func anthropicMessages(history []Message) []any {
	var messages []any
	// Consecutive tool results must share one user message in the Messages API.
	for i := 0; i < len(history); i++ {
		message := history[i]
		if len(message.Native) != 0 {
			messages = append(messages, message.Native)
			continue
		}
		if message.Role == "tool" {
			var results []any
			for ; i < len(history) && history[i].Role == "tool"; i++ {
				item := history[i]
				results = append(results, map[string]any{"type": "tool_result", "tool_use_id": item.CallID, "content": item.Text})
			}
			i--
			messages = append(messages, map[string]any{"role": "user", "content": results})
		} else {
			messages = append(messages, map[string]any{"role": message.Role, "content": message.Text})
		}
	}
	return messages
}

// anthropicStream accumulates Messages API content blocks by index; tool
// input JSON arrives separately as partial strings.
type anthropicStream struct {
	client     *Client
	delta      func(string)
	blocks     map[int]map[string]any
	arguments  map[int]string
	finished   bool
	stopReason string
}

type anthropicDelta struct {
	Type, Text, Thinking, Signature string
	PartialJSON                     string `json:"partial_json"`
	StopReason                      string `json:"stop_reason"`
}

func (s *anthropicStream) handle(data []byte) error {
	var event struct {
		Error json.RawMessage `json:"error"`
		Type  string          `json:"type"`
		Index int             `json:"index"`
		Block map[string]any  `json:"content_block"`
		Delta anthropicDelta  `json:"delta"`
	}
	if err := json.Unmarshal(data, &event); err != nil {
		return fmt.Errorf("invalid model stream: %w", err)
	}
	switch event.Type {
	case "error":
		return s.client.diagnosticError("model reported a streaming error", event.Error)
	case "content_block_start":
		if event.Block == nil {
			return errors.New("missing content block")
		}
		s.blocks[event.Index] = event.Block
	case "content_block_delta":
		return s.applyDelta(event.Index, event.Delta)
	case "message_delta":
		s.stopReason = event.Delta.StopReason
	case "message_stop":
		s.finished = true
	}
	return nil
}

func (s *anthropicStream) applyDelta(index int, delta anthropicDelta) error {
	block := s.blocks[index]
	if block == nil {
		return errors.New("missing content block start")
	}
	switch delta.Type {
	case "text_delta":
		text, _ := block["text"].(string)
		block["text"] = text + delta.Text
		if s.delta != nil {
			s.delta(delta.Text)
		}
	case "input_json_delta":
		s.arguments[index] += delta.PartialJSON
	case "thinking_delta":
		text, _ := block["thinking"].(string)
		block["thinking"] = text + delta.Thinking
	case "signature_delta":
		text, _ := block["signature"].(string)
		block["signature"] = text + delta.Signature
	}
	return nil
}

func (s *anthropicStream) result() (Message, error) {
	var indexes []int
	for index := range s.blocks {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	var content []any
	result := Message{Role: "assistant"}
	for _, index := range indexes {
		block := s.blocks[index]
		if block["type"] == "tool_use" {
			call, err := s.toolCall(index, block)
			if err != nil {
				return Message{}, err
			}
			result.Calls = append(result.Calls, call)
		}
		if text, ok := block["text"].(string); ok {
			result.Text += text
		}
		content = append(content, block)
	}
	if err := validateCalls(result.Calls); err != nil {
		return Message{}, err
	}
	var err error
	result.Native, err = json.Marshal(map[string]any{"role": "assistant", "content": content})
	return result, err
}

// toolCall prefers streamed input JSON and records it on the block for replay.
func (s *anthropicStream) toolCall(index int, block map[string]any) (Call, error) {
	var input json.RawMessage
	if raw := s.arguments[index]; raw != "" {
		input = json.RawMessage(raw)
		block["input"] = input
	} else {
		var err error
		input, err = json.Marshal(block["input"])
		if err != nil {
			return Call{}, err
		}
	}
	id, _ := block["id"].(string)
	name, _ := block["name"].(string)
	return Call{ID: id, Name: name, Arguments: input}, nil
}
