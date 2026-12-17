package engine

// The fixture tests read the engine through Pi's shapes: these are the
// serializers and entry points they use, compiled only into the tests.

import (
	"context"
	"encoding/json"

	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/jsonjs"
)

func NewArray(values ...any) *Array { return jsonjs.NewArray(values...) }

// RunToolCall applies the same argument preparation and hooks as a model
// call, without emitting lifecycle events or appending transcript messages.
// The input call, hook call and outcome call retain the same pointer.
// The selected tool object survives replacement of its entry in tools.
// A nil tools argument uses current.Tools; an explicit empty list overrides it.
// Results and updates retain the tool's pointers unless a hook overrides or fails.
// An update callback's panic propagates synchronously to the executing tool;
// a returned error represents a rejected update promise and rejects the call
// after execution settles. Tools that launch goroutines own their panic boundary.
func RunToolCall(ctx context.Context, call *ai.ContentBlock, tools *ToolList, assistant *ai.Message, current *Context, hooks ToolHooks, update func(*ToolResult) error) (ToolOutcome, error) {
	if tools == nil && current != nil {
		tools = current.Tools
	}
	prepared, err := prepareCall(ctx, call, tools, assistant, current, hooks)
	if err != nil {
		return ToolOutcome{}, err
	}
	if prepared.immediate != nil {
		return *prepared.immediate, nil
	}
	return executeCall(ctx, prepared, assistant, current, hooks, update)
}

// SystemPrompt replays the current collection lazily, like Pi's state getter.
func (s State) SystemPrompt() string {
	prompt, err := s.systemPrompt()
	if err != nil {
		panic(err)
	}
	return prompt
}

func (s State) systemPrompt() (string, error) {
	messages, err := replayMessageValues(s.Messages)
	if err != nil {
		return "", err
	}
	var prompt string
	err = catchFailure(func() error {
		prompt = ai.GetCurrentSystemPrompt(messages)
		return nil
	})
	return prompt, err
}

func (s State) MarshalJSON() ([]byte, error) {
	prompt, err := s.systemPrompt()
	if err != nil {
		return nil, err
	}
	type plain State
	var errorMessage json.RawMessage
	if s.ErrorMessage != nil {
		errorMessage = jsonjs.QuoteString(*s.ErrorMessage)
	}
	return json.Marshal(struct {
		SystemPrompt json.RawMessage `json:"systemPrompt"`
		plain
		ErrorMessage json.RawMessage `json:"errorMessage,omitempty"`
	}{SystemPrompt: jsonjs.QuoteString(prompt), plain: plain(s), ErrorMessage: errorMessage})
}

// MarshalJSON emits exactly the fields belonging to each Pi event variant.
func (e Event) MarshalJSON() ([]byte, error) {
	value := map[string]any{"type": e.Type}
	switch e.Type {
	case "agent_end":
		value["messages"] = messageListOrEmpty(e.Messages)
	case "turn_end":
		value["message"], value["toolResults"] = e.Message, messageListOrEmpty(e.ToolResults)
	case "message_start", "message_end":
		value["message"] = e.Message
	case "message_update":
		value["message"], value["assistantMessageEvent"] = e.Message, e.AssistantMessageEvent
	case "tool_execution_start", "tool_execution_update", "tool_execution_end":
		value["toolCallId"], value["toolName"] = json.RawMessage(jsonjs.QuoteString(e.ToolCallID)), json.RawMessage(jsonjs.QuoteString(e.ToolName))
		if e.Type == "tool_execution_end" {
			value["result"], value["isError"] = e.Result, e.IsError
		} else {
			value["args"] = e.Args
			if e.Type == "tool_execution_update" {
				value["partialResult"] = e.PartialResult
			}
		}
	}
	return json.Marshal(value)
}

func messageListOrEmpty(messages *MessageList) *MessageList {
	if messages == nil {
		return NewList[*ai.Message]()
	}
	return messages
}

func (s *ToolCallSet) Len() int {
	if s == nil {
		return 0
	}
	return len(s.values)
}

// MarshalJSON matches JSON.stringify on Pi's Set.
func (s *ToolCallSet) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }
