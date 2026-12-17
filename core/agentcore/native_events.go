package agentcore

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/telemetry"
)

// nativeToolAudit collects a run's tool traces. Live completion events follow
// completion order; the returned audit follows invocation order, independently
// of parallel-tool scheduling.
type nativeToolAudit struct {
	groups  []nativeToolGroup
	order   map[string]int
	ordinal int
}

type nativeToolGroup struct {
	order  int
	traces []ToolTrace
}

// start records a call's invocation order.
func (t *nativeToolAudit) start(callID string) {
	t.order[callID] = t.ordinal
	t.ordinal++
}

// end records a finished call with any nested invocations it reported, and
// returns the call's own trace.
func (t *nativeToolAudit) end(event engine.Event) ToolTrace {
	var outcome ToolOutcome
	if event.Result != nil {
		raw, _ := json.Marshal(event.Result.Details)
		_ = json.Unmarshal(raw, &outcome)
	}
	trace := outcome.Trace
	if trace.CallID == "" {
		trace = ToolTrace{CallID: event.ToolCallID, Tool: event.ToolName, Args: string(event.Args), Allowed: !event.IsError}
		if event.Result != nil {
			raw, _ := json.Marshal(event.Result.Content)
			text, _, _, _ := ai.ProjectContent(raw)
			trace.ResultMeta = text
			if event.IsError {
				trace.Error = text
			}
		}
	}
	group := nativeToolGroup{order: t.order[event.ToolCallID], traces: []ToolTrace{trace}}
	for _, nested := range outcome.Invocations {
		group.traces = append(group.traces, nested.Trace)
	}
	t.groups = append(t.groups, group)
	return trace
}

// traces is the audit in invocation order.
func (t *nativeToolAudit) traces() []ToolTrace {
	slices.SortStableFunc(t.groups, func(a, b nativeToolGroup) int { return a.order - b.order })
	var out []ToolTrace
	for _, group := range t.groups {
		out = append(out, group.traces...)
	}
	return out
}

// nativeToolUpdateNote is the note a streaming tool update shows a live viewer,
// or "". spawn_subagent emits short lifecycle notes as streaming partials;
// other tools' partial output may contain arbitrary result data and stays
// private to AgentCore.
func nativeToolUpdateNote(event engine.Event) string {
	if event.ToolName != "spawn_subagent" || event.PartialResult == nil || event.PartialResult.Content == nil {
		return ""
	}
	raw, err := json.Marshal(event.PartialResult.Content)
	if err != nil {
		return ""
	}
	note, _, _, err := ai.ProjectContent(raw)
	if err != nil {
		return ""
	}
	return note
}

// nativeTurnOutcomes is the tool outcomes a turn's results carry.
func nativeTurnOutcomes(turn *engine.Turn) ([]ToolOutcome, error) {
	var outcomes []ToolOutcome
	for _, value := range turn.ToolResults.Values() {
		data, err := json.Marshal(value.Details)
		if err != nil {
			return nil, err
		}
		var outcome ToolOutcome
		if json.Unmarshal(data, &outcome) == nil && outcome.Trace.CallID == value.ToolCallID {
			outcomes = append(outcomes, outcome)
		}
	}
	return outcomes, nil
}

// bookkeepingOnly reports whether a turn called tools and every call was an
// executed bookkeeping tool.
func bookkeepingOnly(tools *ToolSet, calls []ToolCall, outcomes []ToolOutcome) bool {
	if len(calls) == 0 || len(outcomes) != len(calls) {
		return false
	}
	for _, outcome := range outcomes {
		if !outcome.Executed {
			return false
		}
	}
	for _, call := range calls {
		if !isBookkeeping(tools, call.Name) {
			return false
		}
	}
	return true
}

// setCancelledOutcome marks a span cancelled, by timeout or by its caller.
func setCancelledOutcome(ctx context.Context, span *telemetry.Span) {
	kind := "request_cancelled"
	if ctx.Err() == context.DeadlineExceeded {
		kind = "request_timeout"
	}
	span.SetSafeOutcome("cancelled", kind)
}
