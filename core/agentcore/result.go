package agentcore

import "encoding/json"

// What a run hands back, and what it emits while running.
//
// These types are the loop's output vocabulary: the terminal RunResult, and
// the StreamEvent increments a live viewer consumes on the way there. They are
// contracts — a consumer renders them and a plugin observes them — so they
// stay separate from the machinery that produces them.

// RunResult is the outcome of a run: the final assistant text, the messages
// the run added, the tool trace, and summed usage.
type RunResult struct {
	Final string `json:"final"`
	// Messages are the messages this run added to the transcript, projected
	// for display: on a fresh run its system prompt, input and replies; on a
	// resumed run only what followed the Restored stored messages, which a
	// consumer already holds from earlier results.
	Messages []Message `json:"messages"`
	// Restored counts the stored messages a native run resumed from.
	Restored   int         `json:"restored,omitempty"`
	Tools      []ToolTrace `json:"tool_calls"`
	Usage      Usage       `json:"usage"`
	Turns      int         `json:"turns"`
	StopReason string      `json:"stop_reason"`
	// CommandResults contains structured receipts from explicit host controls.
	CommandResults map[string]json.RawMessage `json:"command_results,omitempty"`
	// NativeState and NativeTelemetry retain the original Pi artifacts. When
	// present, Messages is only a display projection and must not seed a run.
	NativeState     json.RawMessage `json:"native_state,omitempty"`
	NativeTelemetry json.RawMessage `json:"native_telemetry,omitempty"`
	NativeRevision  string          `json:"native_revision,omitempty"`
	// Compactions lists every context-summary attempt the run made, in order:
	// what triggered it, how it was produced, the estimated tokens before and
	// after, and what it cost. Empty when the run never compacted.
	Compactions []CompactionEvent `json:"compactions,omitempty"`
	// Parked is true when the run ended inside a tool call that is waiting on a
	// human (the ask tool); the answer arrives as a new user message. Distinct
	// from every other stop — the run is neither done nor failed, it is paused.
	Parked bool `json:"parked,omitempty"`
	// Question carries the parked call's validated arguments when Parked is
	// true, so a consumer can render the prompt/options directly from RunResult.
	Question json.RawMessage `json:"question,omitempty"`
}

// StreamEventType classifies an incremental event emitted during a streamed run.
type StreamEventType string

const (
	StreamToken    StreamEventType = "token"    // a text fragment of the assistant's answer
	StreamTool     StreamEventType = "tool"     // a completed tool-call trace
	StreamProgress StreamEventType = "progress" // a plain-language progress note (no tool identifier)

	// Granular lifecycle events (pi's event vocabulary). They are additive: a
	// consumer that only reads token/tool/progress keeps working, while an
	// observability layer can reconstruct turn / message / tool-execution
	// boundaries. Emitted only on a streamed run (nil sink => none).
	StreamAgentStart     StreamEventType = "agent_start"           // run begins
	StreamTurnStart      StreamEventType = "turn_start"            // a reasoning turn begins
	StreamMessageStart   StreamEventType = "message_start"         // assistant message begins (before tokens)
	StreamMessageEnd     StreamEventType = "message_end"           // assistant message complete
	StreamToolExecStart  StreamEventType = "tool_execution_start"  // a tool call begins
	StreamToolExecUpdate StreamEventType = "tool_execution_update" // a streaming tool's partial output (P8)
	StreamToolExecEnd    StreamEventType = "tool_execution_end"    // a tool call finished (carries the trace)
	StreamTurnEnd        StreamEventType = "turn_end"              // the turn (reason + act) is complete
	StreamAgentEnd       StreamEventType = "agent_end"             // run ends (any exit path)
	// StreamQuestion carries a parked call's validated arguments: a tool asked
	// the human a structured question and the run is now waiting on the answer.
	StreamQuestion StreamEventType = "question"
)

// StreamEvent is one increment surfaced to a live viewer (the SSE chat endpoint)
// while a run is in flight. Native callbacks are serialized; background progress
// may arrive from child goroutines. Token/Tool/ToolExecUpdate are emitted by the
// core loop; Progress includes native compaction and run-owned child activity.
// Sinks must not reenter the same run's sink.
type StreamEvent struct {
	Type     StreamEventType
	Token    string          // set when Type == StreamToken
	Tool     *ToolTrace      // set when Type == StreamTool
	Note     string          // set for StreamProgress and textual tool updates
	Question json.RawMessage // set when Type == StreamQuestion (the parked call's args)
	Turn     int
}

// StreamSink receives display events during a run. A nil sink suppresses
// these notifications; native provider execution still consumes its stream.
type StreamSink func(StreamEvent)
