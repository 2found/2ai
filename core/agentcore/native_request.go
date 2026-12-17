package agentcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/2found/2ai/core/agentcore/engine"
	nativehost "github.com/2found/2ai/core/agentcore/host"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/telemetry"
)

// nativeRecalledMemory is the run's recalled memory as a context message ahead
// of its input, or nil when there is none. It enters the transcript, so later
// requests read it from the prompt cache instead of rewriting the prefix, and
// a bullet the request still carries verbatim is not repeated; one covered by a
// compaction summary is, since the summary may have dropped it.
//
// history[i] stands for stored[i]; a stubbed one carries only its role, and is
// decoded from stored the first time a bullet is looked for.
func nativeRecalledMemory(recalled []MemoryEntry, history []*ai.Message, stored []json.RawMessage, stubbed []bool, summary json.RawMessage) *ai.Message {
	if len(recalled) == 0 {
		return nil
	}
	first := 0
	var saved nativehost.Summary
	if len(summary) > 0 && json.Unmarshal(summary, &saved) == nil && saved.PrefixCount > 0 && saved.PrefixCount <= len(history) {
		first = saved.PrefixCount
	}
	var texts []string
	decoded := false
	memory := renderRecalledMemory(recalled, func(bullet string) bool {
		if !decoded {
			decoded = true
			for i := first; i < len(history); i++ {
				message := history[i]
				if message == nil || message.Role != "user" {
					continue
				}
				if stubbed[i] {
					var full ai.Message
					if json.Unmarshal(stored[i], &full) != nil {
						continue
					}
					message = &full
				}
				texts = append(texts, ai.ContentText(message.Content))
			}
		}
		for _, text := range texts {
			if strings.Contains(text, bullet) {
				return true
			}
		}
		return false
	})
	if memory == "" {
		return nil
	}
	return &ai.Message{Role: "user", Content: ai.TextContent(memory), Timestamp: time.Now().UnixMilli()}
}

// observeNativeRequest hands the BeforeProviderRequest hooks a projection of
// the request about to be sent: the model, the visible messages (the system
// prompt first), the tool schemas and the cache identity. Native requests keep
// their provider JSON, so the projection is read-only: a hook that returns a
// different request is reported as a hook failure (use Hooks.Context or
// generation controls to change what is sent).
func (a *Agent) observeNativeRequest(ctx context.Context, model json.RawMessage, view json.RawMessage, tools *engine.ToolList) error {
	var selected struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(model, &selected)
	req := ChatRequest{Model: selected.ID, MaxTokens: a.maxTokens, SessionID: a.cacheKey, CacheKey: a.cacheKey, CacheRetention: a.cacheRetention}
	var raws []json.RawMessage
	if err := json.Unmarshal(view, &raws); err != nil {
		return err
	}
	for _, raw := range raws {
		message, err := ai.ProjectMessage(raw)
		if err != nil {
			return err
		}
		// An empty system message only announces tool changes; Tools
		// carries those.
		if message.Role == RoleSystem && message.Content == "" {
			continue
		}
		req.Messages = append(req.Messages, message)
	}
	if tools != nil {
		for _, tool := range tools.Values() {
			var parameters map[string]any
			_ = json.Unmarshal(tool.Parameters, &parameters)
			req.Tools = append(req.Tools, ToolSchema{Name: tool.Name, Description: tool.Description, Parameters: parameters})
		}
	}
	before, err := json.Marshal(req)
	if err != nil {
		return err
	}
	out, err := a.hooks.runBeforeProviderRequest(ctx, req)
	if err != nil {
		return err
	}
	if after, err := json.Marshal(out); err == nil && !bytes.Equal(before, after) {
		return a.hooks.emitErr("before_provider_request", errors.New("native requests are read-only to this hook; rewrite messages with a Hooks.Context hook"))
	}
	return nil
}

// nativeSystemText is the system prompt a transcript already carries: the
// latest value of the host's section, which a later system message replaces.
// A resumed run that would send the same text appends nothing, so the
// transcript does not gain one identical system message per run.
func nativeSystemText(history []*ai.Message) string {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i] == nil || history[i].Role != "system" {
			continue
		}
		for j := len(history[i].Sections) - 1; j >= 0; j-- {
			if section := history[i].Sections[j]; section.Name == nativeSystemSection {
				if section.Value == nil {
					return ""
				}
				return *section.Value
			}
		}
	}
	return ""
}

const nativeSystemSection = "agentray"

func nativeSystemMessage(system string) *ai.Message {
	return &ai.Message{Role: "system", Content: ai.TextContent(""), Sections: ai.SystemSections{{Name: nativeSystemSection, Value: &system}}, Timestamp: time.Now().UnixMilli()}
}

func (h *ToolHost) nativeTools(ctx context.Context, parent telemetry.Context, safeLabels map[string]telemetry.SafeLabels, events func(StreamEvent)) ([]*engine.Tool, error) {
	definitions, err := h.Definitions(ctx)
	if err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(definitions, &raw); err != nil {
		return nil, err
	}
	build := h.nativeToolFactory(parent, safeLabels, events)
	var tools []*engine.Tool
	for _, declaration := range raw {
		tool, err := build(declaration)
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	h.setToolFactory(build, tools)
	return tools, nil
}

// nativeContextWindow is a native model's declared window, or 0.
func nativeContextWindow(model json.RawMessage) int {
	var declared struct{ ContextWindow int }
	_ = json.Unmarshal(model, &declared)
	return declared.ContextWindow
}

// controlInt reads a numeric request control, or 0.
func controlInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// nativeTranscript is the provider context for a request view: the messages a
// provider reads, normalized.
func nativeTranscript(view json.RawMessage) (ai.TranscriptContext, error) {
	var messages []ai.Message
	if err := json.Unmarshal(view, &messages); err != nil {
		return ai.TranscriptContext{}, err
	}
	visible := messages[:0]
	for _, message := range messages {
		switch message.Role {
		case "system", "user", "assistant", "toolResult":
			visible = append(visible, message)
		}
	}
	return ai.NormalizeContext(ai.Context{Messages: visible}), nil
}

// nativePayloadControls rewrites a provider payload to carry the generation
// controls. lenient keeps the payload when the rewrite fails.
func nativePayloadControls(controls ai.NativeGenerationControls, lenient bool) func(context.Context, json.RawMessage, json.RawMessage) (json.RawMessage, error) {
	return func(_ context.Context, payload, model json.RawMessage) (json.RawMessage, error) {
		var selected struct{ API string }
		if err := json.Unmarshal(model, &selected); err != nil && !lenient {
			return nil, err
		}
		out, err := ai.ApplyNativeControls(selected.API, payload, controls)
		if err != nil && lenient {
			return payload, nil
		}
		return out, err
	}
}

// nativeMessageList decodes encoded messages into an engine list.
func nativeMessageList(raws []json.RawMessage) (*engine.List[*ai.Message], error) {
	messages := engine.NewList[*ai.Message]()
	for _, raw := range raws {
		var message ai.Message
		if err := json.Unmarshal(raw, &message); err != nil {
			return nil, err
		}
		messages.Append(&message)
	}
	return messages, nil
}
