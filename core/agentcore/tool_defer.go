package agentcore

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/jsonjs"
	"github.com/2found/2ai/core/telemetry"
)

// Deferred tool declaration. An extension that implements ToolDeferrer keeps
// some of its tools out of the declared tool list; this file is the host half:
// Definitions skips them, and declareActivated adds each one to the live engine
// tool list between turns once its extension stops deferring it. Tools are only
// ever added, so the transcript's tool-state record grows by appending and the
// provider's prompt-cache prefix is preserved.

// nativeToolFactory builds one engine tool from a Definitions entry.
type nativeToolFactory func(declaration json.RawMessage) (*engine.Tool, error)

// deferredTools is the ToolHost's record of what the engine already declares.
type deferredTools struct {
	mu       sync.Mutex
	build    nativeToolFactory
	declared map[string]bool
}

func (h *ToolHost) setToolFactory(build nativeToolFactory, tools []*engine.Tool) {
	h.deferred.mu.Lock()
	defer h.deferred.mu.Unlock()
	h.deferred.build = build
	h.deferred.declared = make(map[string]bool, len(tools))
	for _, tool := range tools {
		h.deferred.declared[tool.Name] = true
	}
}

// toolDeferred reports whether any extension withholds the tool right now.
func (h *ToolHost) toolDeferred(name string) bool {
	if h.exts == nil {
		return false
	}
	for _, d := range h.exts.deferrers {
		withheld := false
		if h.exts.guard(d, "tool_deferred", func() { withheld = d.ToolDeferred(name) }) == nil && withheld {
			return true
		}
	}
	return false
}

// declareActivated appends the tools whose extension stopped deferring them
// since the last declaration to the engine's live tool list. It runs between
// turns, after the tool results that caused the activation have settled. A
// tool the policy denies is not declared, exactly as at the start of the run.
func (h *ToolHost) declareActivated(ctx context.Context, turn *engine.Turn) error {
	if h.exts == nil || len(h.exts.deferrers) == 0 || turn == nil || turn.Context == nil || turn.Context.Tools == nil {
		return nil
	}
	h.deferred.mu.Lock()
	defer h.deferred.mu.Unlock()
	if h.deferred.build == nil {
		return nil
	}
	definitions, err := h.Definitions(ctx)
	if err != nil {
		return err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(definitions, &raw); err != nil {
		return err
	}
	for _, declaration := range raw {
		var head struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(declaration, &head); err != nil {
			return err
		}
		if h.deferred.declared[head.Name] {
			continue
		}
		tool, err := h.deferred.build(declaration)
		if err != nil {
			return err
		}
		turn.Context.Tools.Append(tool)
		h.deferred.declared[head.Name] = true
	}
	return nil
}

// nativeToolFactory returns the builder that wraps a Definitions entry in an
// engine tool whose execution re-enters governed dispatch.
func (h *ToolHost) nativeToolFactory(parent telemetry.Context, safeLabels map[string]telemetry.SafeLabels, events func(StreamEvent)) nativeToolFactory {
	return func(declaration json.RawMessage) (*engine.Tool, error) {
		tool := new(engine.Tool)
		if err := json.Unmarshal(declaration, &tool.Tool); err != nil {
			return nil, err
		}
		var extra struct{ Label, ExecutionMode string }
		if err := json.Unmarshal(declaration, &extra); err != nil {
			return nil, err
		}
		tool.Label, tool.ExecutionMode = extra.Label, extra.ExecutionMode
		for _, name := range []string{"label", "executionMode", "agentrayPrepareArguments"} {
			delete(tool.Extra, name)
		}
		original, _ := h.tools.Get(tool.Name)
		if preparer, ok := original.(ArgPreparer); ok {
			tool.PrepareArguments = func(raw json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(preparer.PrepareArguments(string(raw))), nil
			}
		}
		tool.Execute = func(ctx context.Context, id string, args any, update func(*engine.ToolResult)) (*engine.ToolResult, error) {
			return telemetry.StartSpan(parent, telemetry.SpanOptions{Name: "agentray.tool.execute", SafeLabels: safeLabels[tool.Name], Attributes: telemetry.NewAttributes(telemetry.Property{Name: "tool.name", Value: tool.Name})}, func(span *telemetry.Span) (*engine.ToolResult, error) {
				ctx = telemetry.WithContext(ctx, span.Context())
				encoded, err := jsonjs.MarshalValue(args)
				if err != nil {
					return nil, err
				}
				params, err := json.Marshal(map[string]any{"toolCallId": id, "toolName": tool.Name, "args": json.RawMessage(encoded)})
				if err != nil {
					return nil, err
				}
				// No automatic replay occurs on this consumer-owned checkpoint
				// path. Every engine execution is a new intention, even when the
				// provider reuses a call ID in a later turn.
				ctx = WithToolInvocationScope(ctx, newEntryID())
				ctx = context.WithValue(ctx, nestedToolEventsKey{}, events)
				raw, audit, err := h.Execute(ctx, params, func(raw json.RawMessage) error {
					var result engine.ToolResult
					if err := json.Unmarshal(raw, &result); err != nil {
						return err
					}
					update(&result)
					return nil
				})
				if err != nil {
					return nil, err
				}
				if !audit.Trace.Allowed {
					span.SetSafeOutcome("failed", "tool_denied")
				}
				var result engine.ToolResult
				if err := json.Unmarshal(raw, &result); err != nil {
					return nil, err
				}
				if result.IsError != nil && *result.IsError {
					span.SetStatus(telemetry.SpanStatus{Status: "error"})
				}
				return &result, nil
			})
		}
		return tool, nil
	}
}
