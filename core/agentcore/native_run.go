package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/2found/2ai/core/agentcore/engine"
	nativehost "github.com/2found/2ai/core/agentcore/host"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/telemetry"
)

// NativeRun supplies an opaque checkpoint and newly authored host input. State
// must come from RunResult.NativeState, never the display Messages projection.
// Consumers persist the checkpoint with their own successful-turn transaction.
type NativeRun struct {
	// Commands are explicit host controls, keyed by installed extension name.
	Commands map[string]json.RawMessage
	// ControlOnly applies commands and checkpoints without making a model request.
	ControlOnly bool
	// State is read in place while the run lasts: settled messages pass
	// through to the next state as their stored bytes, never re-encoded. Do
	// not modify it before RunNative returns.
	State json.RawMessage
	Input []Message
	Task  string
	Sink  StreamSink
	// Lifecycle receives bounded setup steps that happen before the provider
	// loop starts, such as recalling relevant memory.
	Lifecycle  func(string)
	Compaction *nativehost.CompactionPolicy
	// Compact, when set, summarizes the conversation before the run continues:
	// the host's "/compact <focus>". With ControlOnly it only compacts.
	Compact   *ManualCompaction
	Telemetry telemetry.Context
	// SafeToolLabels binds host-approved public tool IDs without reading args,
	// results or private span attributes. Unbound tools have unknown labels.
	SafeToolLabels map[string]telemetry.SafeLabels
	// Checkpoint, when set, receives a resumable NativeState after every
	// settled turn, so a crash mid-run loses at most the turn in flight. It
	// runs on the loop: keep it quick. An error stops the run. Finalizers have
	// not run on these states; the final one is RunResult.NativeState.
	Checkpoint func(ctx context.Context, state json.RawMessage) error
	// Fallback, when set, is the host's fallback ladder shared across runs:
	// its rung, not the checkpoint's model, chooses where requests start. Nil
	// uses a ladder private to this run, resumed on the checkpoint's model.
	// Either way a run that fell back probes the rungs above it again (see
	// ai.FallbackLadder), so it returns to the primary once it recovers.
	Fallback *ai.FallbackLadder
}

// ManualCompaction is a host-requested compaction.
type ManualCompaction struct {
	// Instructions focus this summary, after the standing
	// CompactionSettings.Instructions.
	Instructions string
}

// RunNative connects composed plugins/tools to the native engine. The engine
// owns all turn/tool scheduling; AI owns retry and fallback. This entry point
// uses consumer-owned checkpoints. The server's durable session host additionally
// journals in-flight effects, leases and parked delegations.
func (a *Agent) RunNative(ctx context.Context, input NativeRun) (RunResult, error) {
	if input.Telemetry.IsZero() {
		input.Telemetry = telemetry.FromContext(ctx)
	}
	input.Telemetry = telemetry.SafeContext(input.Telemetry, ctx)
	return telemetry.StartSpan(input.Telemetry, telemetry.SpanOptions{Name: "agentray.agent.run"}, func(span *telemetry.Span) (RunResult, error) {
		input.Telemetry = span.Context()
		result, err := a.runNative(telemetry.WithContext(ctx, span.Context()), input)
		if err == nil || result.StopReason == "aborted" {
			if result.StopReason == "aborted" {
				setCancelledOutcome(ctx, span)
			} else if result.StopReason == "error" {
				span.SetSafeOutcome("failed", "unknown")
			} else if result.StopReason != "" && result.StopReason != "stop" && result.StopReason != "end_turn" {
				span.SetSafeOutcome("stopped", "none")
			}
		}
		span.SetAttributes(telemetry.NewAttributes(
			telemetry.Property{Name: "agent.stop_reason", Value: result.StopReason},
			telemetry.Property{Name: "agent.turns", Value: result.Turns},
			telemetry.Property{Name: "usage.input_tokens", Value: result.Usage.InputTokens},
			telemetry.Property{Name: "usage.output_tokens", Value: result.Usage.OutputTokens},
			telemetry.Property{Name: "usage.cost_usd", Value: result.Usage.CostUSD},
			telemetry.Property{Name: "agent.compactions", Value: len(result.Compactions)},
		))
		cost := result.Usage.CostUSD
		telemetry.ReconcileSafe(telemetry.WithContext(ctx, span.Context()), telemetry.SafeAccounting{Tokens: &telemetry.SafeTokens{Input: float64(result.Usage.InputTokens), Output: float64(result.Usage.OutputTokens), CacheRead: float64(result.Usage.CacheReadTokens), CacheWrite: float64(result.Usage.CacheWriteTokens)}, KnownCostUSD: &cost})
		return result, err
	})
}

func (a *Agent) runNative(ctx context.Context, input NativeRun) (result RunResult, failure error) {
	if a.nativeProvider == nil || len(a.nativeProvider.Candidates) == 0 {
		return result, errors.New("agentcore: native provider is required")
	}
	provider := *a.nativeProvider
	provider.Retry = a.retry
	// summarizer answers the standalone summary call: the compaction model
	// when one is configured, otherwise the run's own models from the one the
	// conversation settled on.
	summarizer := provider
	if a.compactionModel != nil {
		summarizer = *a.compactionModel
		summarizer.Retry = a.retry
	}
	for _, candidate := range slices.Concat(provider.Candidates, summarizer.Candidates) {
		if candidate.Stream == nil || !json.Valid(candidate.Model) {
			return result, errors.New("agentcore: native candidate requires a model and stream")
		}
	}
	checkpoint := nativeCheckpoint{Revision: nativeCheckpointRevision, Messages: json.RawMessage(`[]`)}
	// stored is the checkpoint's transcript, each message the exact bytes it
	// was stored as. A run reads what it needs from them and returns them
	// unchanged: its cost follows the messages it reads or adds, not the
	// length of the thread.
	var stored []json.RawMessage
	transcript, _ := nativehost.ReadMessages(nil)
	selected := 0
	if len(input.State) > 0 {
		var splitErr error
		if stored, splitErr = readNativeCheckpoint(input.State, &checkpoint); splitErr != nil {
			// Report a state that is not JSON as json.Unmarshal does.
			if err := json.Unmarshal(input.State, &nativeCheckpoint{}); err != nil {
				return result, err
			}
		}
		if checkpoint.Revision != nativeCheckpointRevision {
			return result, errors.New("agentcore: unsupported native checkpoint revision")
		}
		if splitErr != nil {
			return result, splitErr
		}
		var err error
		if transcript, err = nativehost.ReadMessages(stored); err != nil {
			return result, err
		}
		// Resume on the candidate the conversation last settled on. When the
		// host has since replaced that model, the conversation continues on the
		// current primary: history is provider-neutral, like a fallback switch.
		for i, candidate := range provider.Candidates {
			if nativehost.SameJSON(checkpoint.Model, candidate.Model) {
				selected = i
				break
			}
		}
	}
	ladder := input.Fallback
	if ladder == nil {
		ladder = &ai.FallbackLadder{}
		ladder.Resume(selected)
	} else {
		selected = min(ladder.Rung(), len(provider.Candidates)-1)
	}
	// history is the engine's view of stored: the engine reads only roles and
	// system messages' tool declarations, so a plain user, assistant or tool
	// result message is a role-only stand-in. Every request is built from the
	// stored bytes instead (encoded), and providers decode what they send.
	history, stubbed, err := nativeHistory(stored, transcript)
	if err != nil {
		return result, err
	}
	// sentSystem is the system prompt the transcript carries; a new system
	// message is appended only when the prompt really changes.
	sentSystem := nativeSystemText(history)
	// settled is the transcript as the engine appends it, each message encoded
	// once: a request and a checkpoint join bytes instead of re-encoding the
	// whole history every turn. added is the part of it this run wrote.
	var settled, added []json.RawMessage
	encoded := make(map[*ai.Message]json.RawMessage, len(history))
	for i, message := range history {
		if message != nil {
			encoded[message] = stored[i]
		}
	}
	encodeParts := func(messages []*ai.Message) ([]json.RawMessage, error) {
		parts := make([]json.RawMessage, len(messages))
		for i, message := range messages {
			if parts[i] = encoded[message]; parts[i] == nil {
				raw, err := json.Marshal(message)
				if err != nil {
					return nil, err
				}
				parts[i] = raw
			}
		}
		return parts, nil
	}
	encode := func(messages []*ai.Message) (json.RawMessage, error) {
		parts, err := encodeParts(messages)
		if err != nil {
			return nil, err
		}
		return joinRawMessages(parts), nil
	}
	rawInput, err := nativehost.InputMessages(input.Input)
	if err != nil {
		return result, err
	}
	goal := checkpoint.Goal
	if goal == "" {
		goal = a.goal
	}
	answerQuestion := false
	if checkpoint.Question != nil && !input.ControlOnly {
		if len(input.Input) == 0 {
			return RunResult{Parked: true, StopReason: "parked", Question: checkpoint.Question.Args, NativeState: append(json.RawMessage(nil), input.State...), NativeRevision: nativeCheckpointRevision}, nil
		}
		if len(input.Input) != 1 || input.Input[0].Role != RoleUser {
			return result, errors.New("parked question requires one new user answer")
		}
		// The native receipt is immutable. The human answer arrives as a new
		// user message, matching the native session host's question protocol.
		answerQuestion = true
	}
	var sinkMu sync.Mutex
	progressOpen := true
	emit := func(event StreamEvent) {
		sinkMu.Lock()
		defer sinkMu.Unlock()
		if progressOpen && input.Sink != nil {
			input.Sink(event)
		}
	}
	ctx = WithRunProgress(ctx, func(note string) { emit(StreamEvent{Type: StreamProgress, Note: note}) })
	defer func() {
		sinkMu.Lock()
		progressOpen = false
		sinkMu.Unlock()
	}()

	h, err := a.openTools(ctx, goal)
	if err != nil {
		return result, err
	}
	defer h.Close()
	defer func() { result = h.CompleteRun(context.WithoutCancel(ctx), result) }()
	ctx = WithGoalRevisionRecorder(h.ctx, func(_ context.Context, revision GoalRevision) error {
		checkpoint.GoalRevisions = append(checkpoint.GoalRevisions, revision)
		return nil
	})
	for _, ext := range h.exts.all {
		if state, ok := ext.(NativeStateContributor); ok && len(checkpoint.Plugins[ext.Name()]) > 0 {
			if err := state.RestoreNativeState(checkpoint.Plugins[ext.Name()]); err != nil {
				return result, fmt.Errorf("restore %s: %w", ext.Name(), err)
			}
		}
	}

	if result.CommandResults, err = h.runCommands(ctx, input.Commands); err != nil {
		return result, err
	}

	system, recalled, err := h.startRun(ctx, input.Task, input.Lifecycle, false)
	if err != nil {
		return result, err
	}
	if len(a.hooks.BeforeAgentStart) > 0 {
		start, err := a.hooks.runBeforeAgentStart(ctx, RunStart{System: system, Messages: slices.Clone(input.Input), Task: input.Task})
		if err != nil {
			return result, err
		}
		system = start.System
		if rawInput, err = nativehost.InputMessages(start.Messages); err != nil {
			return result, fmt.Errorf("before_agent_start: %w", err)
		}
	}
	external, err := json.Marshal(rawInput)
	if err != nil {
		return result, err
	}
	if err := h.ObserveMessageList(ctx, PhaseRestore, 0, stored); err != nil {
		return result, err
	}
	if err := h.ObserveMessages(ctx, PhaseExternalInput, 0, external); err != nil {
		return result, err
	}
	tools, err := h.nativeTools(ctx, input.Telemetry, input.SafeToolLabels, emit)
	if err != nil {
		return result, err
	}
	turnRetry := &failedTurnRetry{policy: a.retry}
	account := func(outcome ai.AttemptOutcome) {
		if message := outcome.Message(); message != nil {
			raw, err := json.Marshal(message)
			if err != nil {
				return
			}
			projected, err := ai.ProjectMessage(raw)
			if err == nil && projected.Usage != nil {
				result.Usage = result.Usage.Add(*projected.Usage)
			}
		}
	}
	var shared nativeSharedRequest
	policy := a.nativeCompactionPolicy(h, input, &provider, &summarizer, &selected, &shared, emit, &result)
	compactor := nativehost.NewCompactor(nativehost.CompactorOptions{Revision: nativeCheckpointRevision, Policy: policy, Usage: func(u Usage) { result.Usage = result.Usage.Add(u) }})
	compactor.Learn(transcript)
	if len(checkpoint.Summary) > 0 {
		if err := compactor.Restore(checkpoint.Summary); err != nil {
			// The full opaque transcript remains available; discard a bad
			// summary rather than replacing evidence or blocking continuation.
			emit(StreamEvent{Type: StreamProgress, Note: "Discarding invalid context summary; retaining full history."})
		}
	}
	if len(checkpoint.Cleared) > 0 {
		if err := compactor.RestoreCleared(checkpoint.Cleared); err != nil {
			emit(StreamEvent{Type: StreamProgress, Note: "Discarding invalid tool-result clearing; retaining full results."})
		}
	}
	// resumable is the checkpoint of the last settled turn. A run that fails after
	// it returns this state, so the consumer can resume from it.
	var resumable struct {
		checkpoint nativeCheckpoint
		count      int
		ok         bool
	}
	safeState := func() json.RawMessage {
		if !resumable.ok {
			return nil
		}
		raw, _ := writeNativeCheckpoint(resumable.checkpoint, settled[:resumable.count])
		return raw
	}
	capture := func(ctx context.Context) error {
		plugins, err := h.nativePluginState()
		if err != nil {
			return err
		}
		resumable.checkpoint = nativeCheckpoint{Question: checkpoint.Question, Goal: h.committedGoal, GoalRevisions: slices.Clone(checkpoint.GoalRevisions), Plugins: plugins, Revision: nativeCheckpointRevision, Model: slices.Clone(provider.Candidates[selected].Model), Summary: compactor.Checkpoint(), Cleared: compactor.Cleared()}
		resumable.count, resumable.ok = len(settled), true
		if input.Checkpoint == nil {
			return nil
		}
		return input.Checkpoint(context.WithoutCancel(ctx), safeState())
	}
	defer func() {
		if failure != nil && result.NativeState == nil {
			if state := safeState(); state != nil {
				result.NativeState, result.NativeRevision = state, nativeCheckpointRevision
			}
		}
	}()
	if input.Compact != nil {
		raw, err := encode(history)
		if err != nil {
			return result, err
		}
		manual := policy.ForWindow(nativeContextWindow(provider.Candidates[selected].Model))
		manual.Instructions = strings.TrimSpace(policy.Instructions + "\n\n" + input.Compact.Instructions)
		if err := compactor.Compact(ctx, h.TransformContext(ctx, raw), manual); err != nil {
			return result, fmt.Errorf("compact: %w", err)
		}
	}
	var pending []Message
	var stopReason string
	bookkeepingTurns := 0
	prepare := func(turn int, model string) (*engine.TurnUpdate, error) {
		prepared, err := h.PrepareTurn(ctx, StepInfo{Turn: turn, BookkeepingTurns: bookkeepingTurns, Model: model, Usage: result.Usage})
		if err != nil {
			return nil, err
		}
		if prepared.StopReason != "" {
			stopReason = prepared.StopReason
		}
		pending = append(pending, prepared.Messages...)
		additions, err := nativehost.InputMessages(pending)
		if err != nil {
			return nil, err
		}
		pending = nil
		messages, err := nativeMessageList(additions)
		if err != nil {
			return nil, err
		}
		system, changed, err := h.RefreshGoal()
		if err != nil {
			return nil, err
		}
		if changed && len(a.hooks.BeforeAgentStart) > 0 {
			// A goal revision re-assembles the prompt; the start hooks shape
			// it again so their edits survive. There are no seeds to shape.
			start, err := a.hooks.runBeforeAgentStart(ctx, RunStart{System: system, Task: input.Task})
			if err != nil {
				return nil, err
			}
			system = start.System
		}
		if changed && system != sentSystem {
			messages.Append(nativeSystemMessage(system))
			sentSystem = system
		}
		if prepared.Note != "" {
			emit(StreamEvent{Type: StreamProgress, Turn: turn, Note: prepared.Note})
		}
		return &engine.TurnUpdate{Messages: messages}, nil
	}
	options := engine.AgentOptions{InitialState: engine.InitialState{Model: provider.Candidates[selected].Model, ThinkingLevel: a.reasoningEffort, Messages: history, Tools: tools}}
	options.Options = map[string]any{}
	if a.maxTokens > 0 {
		options.Options["maxTokens"] = a.maxTokens
	}
	if a.cacheKey != "" {
		options.Options["sessionId"] = a.cacheKey
		options.Options["cacheRetention"] = a.cacheRetention
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if err := ai.ValidateNativeToolChoice(a.toolChoice, names); err != nil {
		return result, err
	}
	if a.toolChoice.Mode != ToolChoiceDefault || a.parallelToolCalls != nil || a.outputSchema != nil {
		options.Options["onPayload"] = nativePayloadControls(ai.NativeGenerationControls{ToolChoice: a.toolChoice, ParallelToolCalls: a.parallelToolCalls, OutputSchema: a.outputSchema}, false)
	}
	// The wrap-up turn after a ceiling keeps its tool declarations, so the
	// provider still reads the cached prefix, and is asked for with tool
	// choice "none" instead; a call made anyway is refused as finalizing.
	wrapUp := func(controls map[string]any) map[string]any {
		controls = maps.Clone(controls)
		controls["toolChoice"] = "none"
		// The "toolChoice" option already carries the choice to a client this
		// payload rewrite does not know, so a rewrite failure keeps the payload.
		controls["onPayload"] = nativePayloadControls(ai.NativeGenerationControls{ToolChoice: ToolChoice{Mode: ToolChoiceNone}, ParallelToolCalls: a.parallelToolCalls, OutputSchema: a.outputSchema}, true)
		return controls
	}
	options.AdmitRequest = func(ctx context.Context, source engine.Request, controls map[string]any) (*engine.RequestAdmission, error) {
		if h.finalizing.Load() {
			controls = wrapUp(controls)
		}
		return nativehost.Admit(ctx, func(ctx context.Context, out *ai.AssistantMessageEventStream, accept func(engine.Request)) (engine.Request, ai.AttemptOutcome, error) {
			var prepared engine.Request
			lastView := map[int]json.RawMessage{}
			recoveryView := map[int]json.RawMessage{}
			final, err := telemetry.StartSpan(input.Telemetry, telemetry.SpanOptions{Name: "agentray.ai.request"}, func(span *telemetry.Span) (ai.AttemptOutcome, error) {
				ctx = telemetry.WithContext(ctx, span.Context())
				trace := ai.NewAttemptTrace(span)
				outcome, failure := provider.Run(ctx, out, ladder.Bind(ai.FallbackRequest{Candidates: len(provider.Candidates),
					Open: func(ctx context.Context, index, _ int) (*ai.AssistantMessageEventStream, error) {
						candidate := provider.Candidates[index]
						prepared = engine.Request{Context: source.Context, Model: candidate.Model, ThinkingLevel: source.ThinkingLevel}
						parts, err := encodeParts(source.Context.Messages.Values())
						if err != nil {
							return nil, &ai.PreparationError{Cause: err}
						}
						var model struct{ ContextWindow int }
						_ = json.Unmarshal(candidate.Model, &model)
						prior := compactor.Accepted()
						shared.index, shared.controls, shared.ok = index, controls, true
						var raw json.RawMessage
						switch recovered := recoveryView[index]; {
						case recovered != nil:
							raw = recovered
						case h.TransformsContext():
							raw, err = compactor.Prepare(ctx, h.TransformContext(ctx, joinRawMessages(parts)), policy.ForWindow(model.ContextWindow))
						default:
							// Nothing rewrites the context: the compactor reads the
							// stored messages as they are, and joins them only for
							// a request that sends them all.
							raw, err = compactor.PrepareMessages(ctx, parts, policy.ForWindow(model.ContextWindow))
						}
						if err != nil {
							var budgetError *nativehost.ContextBudgetError
							if errors.As(err, &budgetError) {
								emit(StreamEvent{Type: StreamProgress, Turn: result.Turns, Note: budgetError.Error()})
							}
							return nil, &ai.PreparationError{Cause: err}
						}
						lastView[index] = slices.Clone(raw)
						if compactor.Accepted() != prior && len(compactor.Checkpoint()) > 0 {
							if err := h.ObserveMessages(ctx, PhaseRebase, result.Turns, raw); err != nil {
								return nil, &ai.PreparationError{Cause: err}
							}
						}
						transcript, err := nativeTranscript(raw)
						if err != nil {
							return nil, &ai.PreparationError{Cause: err}
						}
						// The view is encoded again only for those who read it.
						if hooked := len(a.hooks.BeforeProviderRequest) > 0; hooked || h.ObservesMessages() {
							view, err := json.Marshal(transcript.Messages())
							if err != nil {
								return nil, &ai.PreparationError{Cause: err}
							}
							if err := h.ObserveMessages(ctx, PhaseRequest, result.Turns, view); err != nil {
								return nil, &ai.PreparationError{Cause: err}
							}
							if hooked {
								if err := a.observeNativeRequest(ctx, candidate.Model, view, source.Context.Tools); err != nil {
									return nil, &ai.PreparationError{Cause: err}
								}
							}
						}
						trace.Start(candidate.Model, transcript)
						return candidate.Stream(ctx, slices.Clone(candidate.Model), transcript, maps.Clone(controls))
					},
					Commit: func(_ context.Context, index int) error { selected = index; accept(prepared); return nil },
					Observe: func(ctx context.Context, _ int, attempt ai.FallbackAttempt) error {
						account(attempt.Outcome)
						trace.Finish(attempt)
						turnRetry.observe(attempt)
						return nil
					},
					Recover: func(ctx context.Context, index int, attempt ai.FallbackAttempt) (bool, error) {
						if !ai.IsContextOverflow(attempt.Failure) || attempt.Outcome.Committed || ctx.Err() != nil {
							return false, nil
						}
						var model struct{ ContextWindow int }
						_ = json.Unmarshal(provider.Candidates[index].Model, &model)
						forced := policy.ForWindow(model.ContextWindow)
						forced.Force = true
						// The provider just rejected this view as too large.
						shared.ok = false
						original, _ := encode(source.Context.Messages.Values())
						original = h.TransformContext(ctx, original)
						view, err := compactor.Prepare(ctx, original, forced)
						if err != nil {
							return false, nil
						}
						if len(view) >= len(lastView[index]) {
							return false, nil
						}
						recoveryView[index] = view
						emit(StreamEvent{Type: StreamProgress, Note: "Context overflow rejected before output; retrying once with a smaller request"})
						return true, nil
					},
				}))
				if message := outcome.Message(); message != nil && (message.StopReason == "error" || message.StopReason == "aborted") {
					span.SetStatus(telemetry.SpanStatus{Status: "error"})
					if message.StopReason == "aborted" {
						setCancelledOutcome(ctx, span)
					}
				}
				return outcome, failure
			})
			return prepared, final, err
		})
	}
	finishTurn := func(ctx context.Context, turn *engine.Turn) (string, error) {
		raw, err := json.Marshal(turn.Message)
		if err != nil {
			return "", err
		}
		message, err := ai.ProjectMessage(raw)
		if err != nil {
			return "", err
		}
		outcomes, err := nativeTurnOutcomes(turn)
		if err != nil {
			return "", err
		}
		if bookkeepingOnly(h.tools, message.ToolCalls, outcomes) {
			bookkeepingTurns++
		}
		decision, err := h.FinishTurn(ctx, CompletedTurn{Info: StopInfo{Final: message.Content, Turns: result.Turns, Tools: slices.Clone(result.Tools)}, Usage: result.Usage, Model: turn.Message.Model, StopReason: turn.Message.StopReason, Calls: message.ToolCalls, Outcomes: outcomes})
		if err != nil {
			return "", err
		}
		pending = append(pending, decision.Inject...)
		if decision.StopReason != "" {
			stopReason = decision.StopReason
		}
		if decision.Parked {
			stopReason = "parked"
			result.Parked = true
			for _, outcome := range outcomes {
				if outcome.Parked {
					result.Question = json.RawMessage(outcome.Trace.Args)
					checkpoint.Question = &nativeQuestion{CallID: outcome.Trace.CallID, Args: result.Question}
					break
				}
			}
			emit(StreamEvent{Type: StreamQuestion, Turn: result.Turns, Question: result.Question})
		}
		if decision.Note != "" {
			emit(StreamEvent{Type: StreamProgress, Turn: result.Turns, Note: decision.Note})
		}
		if decision.End {
			return "end", nil
		}
		if len(message.ToolCalls) == 0 && !decision.Continue {
			if len(pending) > 0 {
				return "continue", nil
			}
		}
		if decision.Continue {
			return "continue", nil
		}
		return "", nil
	}
	options.FinishTurn = func(ctx context.Context, turn *engine.Turn) (string, error) {
		decision, err := finishTurn(ctx, turn)
		if err != nil {
			return "", err
		}
		decision = turnRetry.decide(ctx, turn, decision, func(n string) { emit(StreamEvent{Type: StreamProgress, Turn: result.Turns, Note: n}) })
		// Every message of the turn has settled: a safe point to resume from.
		if err := capture(ctx); err != nil {
			return "", fmt.Errorf("checkpoint: %w", err)
		}
		return decision, nil
	}
	options.PrepareNextTurnWithContext = func(ctx context.Context, turn *engine.Turn) (*engine.TurnUpdate, error) {
		if err := h.declareActivated(ctx, turn); err != nil {
			return nil, err
		}
		return prepare(result.Turns+1, turn.Message.Model)
	}
	agent, err := engine.NewAgent(options)
	if err != nil {
		return result, err
	}
	// settled starts as the agent's own initial transcript: the engine opens
	// an empty history with its tool declarations without an event.
	for _, message := range agent.State().Messages.Values() {
		raw := encoded[message]
		if raw == nil {
			if raw, err = json.Marshal(message); err != nil {
				return result, err
			}
			added = append(added, raw)
		}
		settled, encoded[message] = append(settled, raw), raw
	}
	audit := nativeToolAudit{order: map[string]int{}}
	defer func() { result.Tools = audit.traces() }()
	agent.Subscribe(&engine.Listener{Handle: func(ctx context.Context, event engine.Event) error {
		stream := StreamEvent{Turn: result.Turns}
		switch event.Type {
		case "agent_start":
			stream.Type = StreamAgentStart
		case "agent_end":
			stream.Type = StreamAgentEnd
		case "turn_start":
			result.Turns++
			stream.Type = StreamTurnStart
			stream.Turn = result.Turns
		case "turn_end":
			stream.Type = StreamTurnEnd
		case "message_start":
			if event.Message.Role != "assistant" {
				return nil
			}
			stream.Type = StreamMessageStart
			stream.Turn = result.Turns
		case "message_update":
			if event.AssistantMessageEvent.Type != "text_delta" {
				return nil
			}
			stream.Type = StreamToken
			stream.Token = event.AssistantMessageEvent.Delta
		case "message_end":
			data, err := json.Marshal(event.Message)
			if err != nil {
				return err
			}
			settled, encoded[event.Message] = append(settled, data), data
			added = append(added, data)
			if err := h.ObserveMessages(ctx, PhaseAppend, result.Turns, joinRawMessages([]json.RawMessage{data})); err != nil {
				return err
			}
			if event.Message.Role != "assistant" {
				return nil
			}
			projected, err := ai.ProjectMessage(data)
			if err != nil {
				return err
			}
			if err := a.hooks.runMessageEnd(ctx, projected); err != nil {
				return err
			}
			result.Final = projected.Content
			result.StopReason = event.Message.StopReason
			stream.Type = StreamMessageEnd
		case "tool_execution_start":
			audit.start(event.ToolCallID)
			stream.Type = StreamToolExecStart
			stream.Tool = &ToolTrace{CallID: event.ToolCallID, Tool: event.ToolName, Args: string(event.Args)}
		case "tool_execution_update":
			note := nativeToolUpdateNote(event)
			if note == "" {
				return nil
			}
			stream.Type = StreamToolExecUpdate
			stream.Note = note
		case "tool_execution_end":
			stream.Type = StreamToolExecEnd
			trace := audit.end(event)
			stream.Tool = &trace
			emit(stream)
			emit(StreamEvent{Type: StreamTool, Turn: result.Turns, Tool: &trace})
			return nil
		default:
			return nil
		}
		emit(stream)
		return nil
	}})

	reason, err := h.ControlRun(ctx, StepInfo{Turn: 1, Model: a.model})
	if err != nil {
		return result, err
	}
	if reason != "" {
		stopReason = reason
	}
	if input.ControlOnly && stopReason == "" {
		stopReason = "controlled"
	}
	if stopReason == "" {
		first, err := prepare(1, a.model)
		if err != nil {
			return result, err
		}
		var prompts []*ai.Message
		if system != sentSystem {
			prompts = append(prompts, nativeSystemMessage(system))
			sentSystem = system
		}
		if memory := nativeRecalledMemory(recalled, history, stored, stubbed, checkpoint.Summary); memory != nil {
			prompts = append(prompts, memory)
		}
		for _, raw := range rawInput {
			var message ai.Message
			if err := json.Unmarshal(raw, &message); err != nil {
				return result, err
			}
			prompts = append(prompts, &message)
		}
		prompts = append(prompts, first.Messages.Values()...)
		if answerQuestion {
			checkpoint.Question = nil
		}
		failure = agent.Prompt(ctx, engine.MessageValues(prompts))
	}

	state := agent.State()
	if stopReason != "" {
		result.StopReason = stopReason
	}
	if state.ErrorMessage != nil && *state.ErrorMessage != "" && failure == nil {
		failure = errors.New(*state.ErrorMessage)
	}
	// settled is state.Messages as each message settled. The stored part was
	// validated closed on the way in, so the transcript is closed when what
	// this run added is: a run stopped inside a tool batch leaves no
	// resumable transcript, and the last settled turn's state is returned
	// instead.
	if state.Messages.Len() != len(settled) {
		return result, errors.Join(failure, errors.New("agentcore: native transcript diverged from its settled messages"))
	}
	if err := nativehost.ValidateMessageList(added); err != nil {
		return result, errors.Join(failure, err)
	}
	result.Restored = len(stored)
	for _, raw := range added {
		projected, err := ai.ProjectMessage(raw)
		if err != nil {
			return result, errors.Join(failure, err)
		}
		result.Messages = append(result.Messages, projected)
	}
	finalResult := result
	finalResult.Usage = finalResult.Usage.Add(a.peekChildUsage())
	for i := len(h.exts.all) - 1; i >= 0; i-- {
		ext := h.exts.all[i]
		if f, ok := ext.(RunFinalizer); ok {
			finalResult.Usage = result.Usage.Add(a.peekChildUsage())
			var err error
			if panicErr := safe(func() { err = f.FinalizeRun(ctx, finalResult, failure) }); panicErr != nil {
				err = panicErr
			}
			if err != nil {
				return result, errors.Join(failure, fmt.Errorf("finalize %s: %w", ext.Name(), err))
			}
		}
	}
	pluginState, err := h.nativePluginState()
	if err != nil {
		return result, errors.Join(failure, err)
	}
	checkpoint = nativeCheckpoint{Question: checkpoint.Question, Goal: h.committedGoal, GoalRevisions: checkpoint.GoalRevisions, Plugins: pluginState, Revision: nativeCheckpointRevision, Model: slices.Clone(provider.Candidates[selected].Model), Summary: compactor.Checkpoint(), Cleared: compactor.Cleared()}
	result.NativeRevision = nativeCheckpointRevision
	result.NativeState, err = writeNativeCheckpoint(checkpoint, settled)
	if err != nil {
		return result, errors.Join(failure, err)
	}

	return result, failure
}
