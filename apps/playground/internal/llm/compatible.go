package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
)

func (c *Client) compatible(ctx context.Context, system string, history []Message, tools []Tool, delta func(string)) (Message, error) {
	body := compatibleBody(c.config.Model, system, history, tools)
	response, err := c.request(ctx, http.MethodPost, "/chat/completions", body)
	if err != nil {
		return Message{}, err
	}
	defer response.Body.Close()
	state := &compatibleStream{client: c, delta: delta, message: map[string]any{"role": "assistant"}, calls: map[int]map[string]any{}}
	err = stream(response.Body, state.handle)
	if err != nil {
		return Message{}, err
	}
	if !state.finished {
		return Message{}, errors.New("model stream ended before completion; no tool calls were executed")
	}
	if state.finishReason == "length" || state.finishReason == "content_filter" {
		return Message{}, fmt.Errorf("model response stopped: %s", state.finishReason)
	}
	return state.result()
}

func compatibleBody(model, system string, history []Message, tools []Tool) map[string]any {
	messages := []any{map[string]any{"role": "system", "content": system}}
	for _, message := range history {
		if len(message.Native) != 0 {
			messages = append(messages, message.Native)
			continue
		}
		item := map[string]any{"role": message.Role, "content": message.Text}
		if message.Role == "tool" {
			item["tool_call_id"] = message.CallID
		}
		messages = append(messages, item)
	}
	functions := make([]any, 0, len(tools))
	for _, tool := range tools {
		functions = append(functions, map[string]any{"type": "function", "function": tool})
	}
	body := map[string]any{"model": model, "messages": messages, "stream": true}
	if len(functions) != 0 {
		body["tools"] = functions
	}
	return body
}

// compatibleStream accumulates one chat-completions stream into the assistant
// message and its tool calls, keyed by the provider's call index.
type compatibleStream struct {
	client       *Client
	delta        func(string)
	message      map[string]any
	calls        map[int]map[string]any
	finished     bool
	finishReason string
}

func (s *compatibleStream) handle(data []byte) error {
	if bytes.Equal(data, []byte("[DONE]")) {
		return nil
	}
	var chunk struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Delta        map[string]any `json:"delta"`
			FinishReason *string        `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &chunk); err != nil {
		return fmt.Errorf("invalid model stream: %w", err)
	}
	if len(chunk.Error) != 0 && string(chunk.Error) != "null" {
		return s.client.diagnosticError("model reported a streaming error", chunk.Error)
	}
	if len(chunk.Choices) == 0 {
		return nil
	}
	choice := chunk.Choices[0]
	if choice.FinishReason != nil {
		s.finished, s.finishReason = true, *choice.FinishReason
	}
	if text, ok := choice.Delta["content"].(string); ok && s.delta != nil {
		s.delta(text)
	}
	if chunks, ok := choice.Delta["tool_calls"].([]any); ok {
		if err := s.mergeCalls(chunks); err != nil {
			return err
		}
	}
	delete(choice.Delta, "tool_calls")
	mergeDelta(s.message, choice.Delta)
	return nil
}

func (s *compatibleStream) mergeCalls(chunks []any) error {
	for _, value := range chunks {
		part, ok := value.(map[string]any)
		if !ok {
			return errors.New("invalid tool call chunk")
		}
		position, ok := part["index"].(float64)
		if !ok || position < 0 || position > 128 {
			return errors.New("invalid tool call index")
		}
		index := int(position)
		if s.calls[index] == nil {
			s.calls[index] = map[string]any{}
		}
		delete(part, "index")
		mergeDelta(s.calls[index], part)
	}
	return nil
}

func (s *compatibleStream) result() (Message, error) {
	var indexes []int
	for index := range s.calls {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	var wireCalls []any
	result := Message{Role: "assistant"}
	result.Text, _ = s.message["content"].(string)
	for _, index := range indexes {
		item := s.calls[index]
		wireCalls = append(wireCalls, item)
		var wire struct {
			ID       string                           `json:"id"`
			Function struct{ Name, Arguments string } `json:"function"`
		}
		encoded, _ := json.Marshal(item)
		if err := json.Unmarshal(encoded, &wire); err != nil {
			return Message{}, err
		}
		result.Calls = append(result.Calls, Call{ID: wire.ID, Name: wire.Function.Name, Arguments: json.RawMessage(wire.Function.Arguments)})
	}
	if len(wireCalls) != 0 {
		s.message["tool_calls"] = wireCalls
	}
	if err := validateCalls(result.Calls); err != nil {
		return Message{}, err
	}
	var err error
	result.Native, err = json.Marshal(s.message)
	return result, err
}

func mergeDelta(target, part map[string]any) {
	for key, value := range part {
		if value == nil {
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			current, _ := target[key].(map[string]any)
			if current == nil {
				current = map[string]any{}
				target[key] = current
			}
			mergeDelta(current, nested)
		} else if text, ok := value.(string); ok && (key == "content" || key == "arguments" || key == "reasoning_content" || key == "refusal") {
			previous, _ := target[key].(string)
			target[key] = previous + text
		} else {
			target[key] = value
		}
	}
}
