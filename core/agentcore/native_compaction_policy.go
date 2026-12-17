package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	nativehost "github.com/2found/2ai/core/agentcore/host"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/telemetry"
)

// nativeSharedRequest is the request the loop is about to send, bound by
// AdmitRequest before each compaction check. Admission is serialized, so one
// slot is enough.
type nativeSharedRequest struct {
	index    int
	controls map[string]any
	ok       bool
}

// nativeCompactionPolicy builds one run's compaction policy: the budget and
// clearing rules, the archive and reattach seams installed by extensions, the
// summarizers (a standalone fold over a text rendering, and a summary asked of
// the live conversation when its request can be shared), and the
// before_compact hook. selected and shared are read when a summary is due, so
// they are the run's own variables, not copies.
func (a *Agent) nativeCompactionPolicy(h *ToolHost, input NativeRun, provider, summarizer *ai.FallbackProvider, selected *int, shared *nativeSharedRequest, emit func(StreamEvent), result *RunResult) nativehost.CompactionPolicy {
	budget := effectiveBudget(a.limits.MaxContextTokens, a.contextWindow)
	policy := nativehost.CompactionPolicy{Budget: budget, KeepRecent: a.compaction.keepRecent(budget), Clearing: a.compaction.ClearToolResults}
	if input.Compaction != nil {
		policy = *input.Compaction
	}
	policy.Task = input.Task
	// A skill's instructions stay in force for the whole run.
	policy.Clearing.ExcludeTools = append(slices.Clone(policy.Clearing.ExcludeTools), readSkillToolName)
	if policy.Clearing.CacheTTL == 0 {
		switch a.cacheRetention {
		case "long":
			policy.Clearing.CacheTTL = time.Hour
		case "none":
			policy.Clearing.CacheTTL = time.Nanosecond
		}
	}
	if policy.Reattach == nil {
		policy.Reattach = h.reattach
	}
	if policy.Archive == nil {
		for _, ext := range h.exts.all {
			if archive, ok := ext.(ToolResultArchiver); ok {
				policy.Archive = func(ctx context.Context, name, id, text string) (string, error) {
					return archive.ArchiveToolResult(ctx, ToolCall{ID: id, Name: name}, text)
				}
				break
			}
		}
	}
	if policy.Instructions == "" {
		policy.Instructions = a.compaction.Instructions
	}
	if policy.Summarize == nil {
		// summaryCall runs one summary request and returns the model's reply text.
		summaryCall := func(ctx context.Context, provider *ai.FallbackProvider, mode string, start, limit int, open func(index int) (ai.TranscriptContext, map[string]any)) (string, Usage, error) {
			emit(StreamEvent{Type: StreamProgress, Note: "Compacting context"})
			defer func() {
				emit(StreamEvent{Type: StreamProgress, Note: "Context summary chunk settled; compaction may continue"})
			}()
			var usage Usage
			out := ai.NewAssistantMessageEventStream()
			final, err := telemetry.StartSpan(input.Telemetry, telemetry.SpanOptions{Name: "agentray.ai.compaction", Attributes: telemetry.NewAttributes(telemetry.Property{Name: "compaction.mode", Value: mode})}, func(span *telemetry.Span) (ai.AttemptOutcome, error) {
				ctx = telemetry.WithContext(ctx, span.Context())
				trace := ai.NewAttemptTrace(span)
				return provider.Run(ctx, out, ai.FallbackRequest{Start: start, Candidates: limit,
					Open: func(ctx context.Context, index, _ int) (*ai.AssistantMessageEventStream, error) {
						candidate := provider.Candidates[index]
						transcript, controls := open(index)
						trace.Start(candidate.Model, transcript)
						return candidate.Stream(ctx, slices.Clone(candidate.Model), transcript, controls)
					},
					Observe: func(ctx context.Context, _ int, attempt ai.FallbackAttempt) error {
						trace.Finish(attempt)
						if message := attempt.Outcome.Message(); message != nil {
							raw, _ := json.Marshal(message)
							projected, err := ai.ProjectMessage(raw)
							if err != nil {
								return err
							}
							if projected.Usage != nil {
								usage = usage.Add(*projected.Usage)
							}
						}
						return nil
					},
				})
			})
			out.End()
			if err != nil {
				return "", usage, err
			}
			message := final.Message()
			if message == nil || message.StopReason == "error" || message.StopReason == "aborted" {
				return "", usage, errors.New("native compaction failed")
			}
			raw, _ := json.Marshal(message)
			projected, err := ai.ProjectMessage(raw)
			if err == nil && (len(projected.ToolCalls) > 0 || message.StopReason == "toolUse" || message.StopReason == "length") {
				return "", usage, errors.New("native compaction did not produce a complete text summary")
			}
			return projected.Content, usage, err
		}
		// allowance sizes the handoff against actual input capacity. A low
		// trigger must not erase critical facts merely to fit below an
		// immutable tool head.
		allowance := func(prefix json.RawMessage) (int, error) {
			effectiveBudget := policy.Budget
			inputCeiling := policy.MaxInputTokens
			if effectiveBudget <= 0 {
				effectiveBudget = 64 * 1024
			}
			for _, candidate := range provider.Candidates {
				var model struct{ ContextWindow int }
				_ = json.Unmarshal(candidate.Model, &model)
				if candidateBudget := policy.ForWindow(model.ContextWindow).Budget; candidateBudget > 0 {
					effectiveBudget = min(effectiveBudget, candidateBudget)
				}
				if ceiling := policy.ForWindow(model.ContextWindow).MaxInputTokens; ceiling > 0 && (inputCeiling <= 0 || ceiling < inputCeiling) {
					inputCeiling = ceiling
				}
			}
			summaryBudget := effectiveBudget
			if inputCeiling > 0 {
				summaryBudget = inputCeiling
			}
			return nativehost.SummaryAllowance(prefix, policy.Task, summaryBudget)
		}
		inputBudget := 64 * 1024 // conservative input ceiling for an unknown window
		for _, candidate := range summarizer.Candidates {
			var model struct{ ContextWindow int }
			_ = json.Unmarshal(candidate.Model, &model)
			if model.ContextWindow > 0 {
				inputBudget = min(inputBudget, max(256, model.ContextWindow-min(4096, max(256, model.ContextWindow/4))-1024))
			}
		}
		// The standalone summarizer reads a text rendering of the prefix, not its
		// native JSON: signatures, usage records and inline image bytes cost
		// tokens and tell a summarizer nothing. A prefix too long for one call
		// is folded on message boundaries.
		policy.Summarize = func(ctx context.Context, prefix json.RawMessage, focus string) (string, Usage, error) {
			summaryTokens, err := allowance(prefix)
			if err != nil {
				return "", Usage{}, err
			}
			var messages []json.RawMessage
			if err := json.Unmarshal(prefix, &messages); err != nil {
				return "", Usage{}, err
			}
			instructions := nativehost.SummaryInstructions(summaryTokens, focus, false)
			// The scratchpad is discarded, so it gets its own output room.
			controls := map[string]any{"maxTokens": summaryTokens + min(summaryTokens, 4096), "reasoning": "off", "toolChoice": "none", "cacheRetention": "none"}
			reserve := (len(nativehost.SummarySystemPrompt)+len(instructions))/4 + summaryTokens + 256
			return nativehost.FoldRendered(ctx, nativehost.RenderTranscript(messages), max(256, inputBudget-reserve), func(ctx context.Context, previous, segment string) (string, Usage, error) {
				content := "<conversation>\n" + segment + "\n</conversation>\n\n" + instructions
				if previous != "" {
					content = "<summary_so_far>\n" + previous + "\n</summary_so_far>\n\nThe conversation continues below. Fold it into the summary so far and write one updated handoff.\n\n" + content
				}
				start := *selected
				if a.compactionModel != nil {
					start = 0
				}
				reply, usage, err := summaryCall(ctx, summarizer, "standalone", start, len(summarizer.Candidates), func(int) (ai.TranscriptContext, map[string]any) {
					return ai.NormalizeContext(ai.Context{SystemPrompt: nativehost.SummarySystemPrompt, Messages: []ai.Message{{Role: "user", Content: ai.TextContent(content)}}}), maps.Clone(controls)
				})
				if err != nil {
					return "", usage, err
				}
				return nativehost.ClampSummary(nativehost.ExtractSummary(reply), summaryTokens), usage, nil
			})
		}
		// Unless StandaloneSummary is set the summary is first asked for as one more turn
		// of the live conversation: the provider reads the whole transcript from
		// its prompt cache, and one call replaces a chain of folds. A forced
		// tool choice or an output schema would shape the reply, so those runs
		// keep the standalone summarizer.
		if !a.compaction.StandaloneSummary && policy.SummarizeView == nil && a.toolChoice.Mode == ToolChoiceDefault && a.outputSchema == nil {
			policy.SummarizeView = func(ctx context.Context, request nativehost.SummaryRequest) (string, Usage, error) {
				if !shared.ok {
					return "", Usage{}, errors.New("no live request to share")
				}
				index, controls := shared.index, shared.controls
				var model struct{ ContextWindow int }
				_ = json.Unmarshal(provider.Candidates[index].Model, &model)
				if ceiling := policy.ForWindow(model.ContextWindow).MaxInputTokens; ceiling > 0 && nativehost.ContextTokens(request.View)+1024 > ceiling {
					return "", Usage{}, errors.New("the live request does not leave room for a summary instruction")
				}
				var raws []json.RawMessage
				if err := json.Unmarshal(request.View, &raws); err != nil || request.Cut <= 0 || request.Cut > len(raws) {
					return "", Usage{}, errors.New("invalid summary view")
				}
				prefix, _ := json.Marshal(raws[:request.Cut])
				summaryTokens, err := allowance(prefix)
				if err != nil {
					return "", Usage{}, err
				}
				var messages []ai.Message
				if err := json.Unmarshal(request.View, &messages); err != nil {
					return "", Usage{}, err
				}
				visible := messages[:0]
				for _, message := range messages {
					switch message.Role {
					case "system", "user", "assistant", "toolResult":
						visible = append(visible, message)
					}
				}
				visible = append(visible, ai.Message{Role: "user", Content: ai.TextContent(nativehost.SummaryInstructions(summaryTokens, request.Instructions, true)), Timestamp: time.Now().UnixMilli()})
				transcript := ai.NormalizeContext(ai.Context{Messages: visible})
				// Everything that keys the provider's cache stays as the live
				// request sent it: tools, tool choice, reasoning and the
				// cleared view. Only the output allowance grows, so the
				// scratchpad and the handoff both fit.
				controls = maps.Clone(controls)
				if want := summaryTokens + min(summaryTokens, 4096); controlInt(controls["maxTokens"]) < want {
					controls["maxTokens"] = want
				}
				reply, usage, err := summaryCall(ctx, provider, "shared", index, index+1, func(int) (ai.TranscriptContext, map[string]any) {
					return transcript, maps.Clone(controls)
				})
				if err != nil {
					return "", usage, err
				}
				// A reply without the block is the model carrying on with the
				// task, not a handoff.
				if !strings.Contains(reply, "<summary>") {
					return "", usage, errors.New("shared compaction reply carried no summary block")
				}
				return nativehost.ClampSummary(nativehost.ExtractSummary(reply), summaryTokens), usage, nil
			}
		}
	}
	if len(a.hooks.BeforeCompact) > 0 && policy.Allow == nil {
		policy.Allow = func(ctx context.Context, prefix json.RawMessage) bool {
			var raws []json.RawMessage
			_ = json.Unmarshal(prefix, &raws)
			settings := a.compaction
			settings.KeepRecentTokens = policy.KeepRecent
			request := CompactRequest{Turn: result.Turns, Budget: policy.Budget, Settings: settings}
			for _, raw := range raws {
				if message, err := ai.ProjectMessage(raw); err == nil {
					request.Messages = append(request.Messages, message)
				}
			}
			decision, err := a.hooks.runBeforeCompact(ctx, request)
			if err != nil {
				return false
			}
			if decision.Messages != nil {
				_ = a.hooks.emitErr("before_compact", errors.New("a native run keeps its transcript: this hook can skip a compaction but cannot replace the messages; use CompactionSettings.Instructions to shape the summary"))
			}
			return !decision.Skip
		}
	}
	observeCompaction := policy.Observe
	policy.Observe = func(event nativehost.CompactionEvent) {
		result.Compactions = append(result.Compactions, event)
		if observeCompaction != nil {
			observeCompaction(event)
		}
	}
	return policy
}
