package agentcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/telemetry"
	"github.com/2found/2ai/core/telemetry/export"
)

// Payload capture is opt-in: an opted-in host sees the provider's error text,
// and one that did not still gets a bounded failure kind for the refused
// admission instead of "unknown".
func TestNativeTelemetryIncludesFailedFallbackAndPreservesCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name      string
		limits    []telemetry.Limits
		admission string
	}{
		{"payloads", []telemetry.Limits{{Payloads: 16}}, "admission failed"},
		{"operational", nil, "provider_admission"},
	} {
		t.Run(tc.name, func(t *testing.T) { nativeTelemetryFallbackCase(t, tc.limits, tc.admission) })
	}
}

func nativeTelemetryFallbackCase(t *testing.T, limits []telemetry.Limits, admission string) {
	signature := "opaque-native-signature"
	script := ai.ScriptedStream(
		ai.Message{Role: "assistant", StopReason: "toolUse", Usage: &ai.Usage{Input: 3, Observation: ai.UsageObservation{UsageObserved: true, UsageSource: "explicit"}}, Content: ai.BlockContent(
			ai.ContentBlock{Type: "thinking", Thinking: "private", ThinkingSignature: &signature},
			ai.ContentBlock{Type: "toolCall", ID: "c1", Name: "echo", Arguments: json.RawMessage(`{}`)},
		)},
		ai.Message{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "finished"}), Usage: &ai.Usage{Input: 5, Observation: ai.UsageObservation{UsageObserved: true, UsageSource: "explicit"}}},
	)
	provider := &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{
		{Model: json.RawMessage(`{"id":"unavailable"}`), Stream: func(context.Context, json.RawMessage, ai.TranscriptContext, map[string]any) (*ai.AssistantMessageEventStream, error) {
			return nil, errors.New("admission failed")
		}},
		{Model: json.RawMessage(`{"id":"failed"}`), Stream: ai.ScriptedStream(ai.Message{Role: "assistant", StopReason: "error", Content: ai.BlockContent(), Usage: &ai.Usage{Input: 2, Observation: ai.UsageObservation{UsageObserved: true, UsageSource: "explicit"}}})},
		{Model: json.RawMessage(`{"id":"test"}`), Stream: script},
	}}
	retry := agentcore.RetryPolicy{MaxAttempts: 1}
	effects := 0
	a, err := agentcore.New(agentcore.Config{Model: "test", NativeProvider: provider, Retry: &retry,
		Tools: agentcore.NewToolSet(agentcore.StringTool{ToolName: "echo", Properties: agentcore.StringProperties(), Required: []string{}, Execute: func(context.Context, map[string]string) (string, error) { effects++; return "ok", nil }}), Policy: agentcore.NewAllowList("echo"),
	})
	if err != nil {
		t.Fatal(err)
	}
	type attempt struct{ model, err, stop string }
	var records []attempt
	backend := export.New(func(batch export.Batch) {
		if len(batch.SpanTimings) != len(batch.Spans) {
			t.Error("settled native spans lost individual timings")
		}
		for _, span := range batch.Spans {
			for _, event := range span.Events {
				if event.Name == "agentray.ai.attempt" {
					if ms, ok := event.Attributes.Get("ai.duration_ms").(int64); !ok || ms < 0 {
						t.Error("attempt lacks numeric latency without private trace parsing")
					}
					if number, ok := event.Attributes.Get("ai.attempt").(int); !ok || number < 1 {
						t.Error("attempt lacks numeric identity")
					}
					if kind, ok := event.Attributes.Get("ai.failure_kind").(string); !ok || (kind != "none" && kind != "unknown" && kind != "provider_admission") {
						t.Error("attempt lacks bounded failure diagnostic")
					}
					if _, ok := event.Attributes.Get("ai.output_committed").(bool); !ok {
						t.Error("attempt lacks replay fence diagnostic")
					}
				}
			}
		}
		for _, span := range batch.Spans {
			for _, event := range span.Events {
				if event.Name != "agentray.ai.attempt" {
					continue
				}
				text := func(name string) string { v, _ := event.Attributes.Get(name).(string); return v }
				a := attempt{model: text("gen_ai.request.model"), err: text("error.type")}
				if raw := text("llm.trace"); raw != "" { // a captured payload carries the provider's text
					var trace struct{ Error *struct{ Message string } }
					if json.Unmarshal([]byte(raw), &trace) == nil && trace.Error != nil {
						a.err = trace.Error.Message
					}
				}
				if reasons, ok := event.Attributes.Get("gen_ai.response.finish_reasons").([]string); ok && len(reasons) > 0 {
					a.stop = reasons[0]
				}
				records = append(records, a)
			}
		}
	}, limits...)
	safe, err := telemetry.NewSafeObserver(telemetry.SafeObserverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := telemetry.WithSafeObserver(context.Background(), safe, telemetry.SafeExecution{ExecutionID: "native-run"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.RunNative(ctx, agentcore.NativeRun{Input: []agentcore.Message{{Role: agentcore.RoleUser, Content: "run echo"}}, Telemetry: backend})
	if err != nil {
		t.Fatal(err)
	}
	var models []string
	for _, record := range records {
		models = append(models, record.model)
	}
	if !reflect.DeepEqual(models, []string{"unavailable", "failed", "test", "test"}) || records[0].err != admission || records[1].stop != "error" {
		t.Fatalf("attempts lost/duplicated: %+v", records)
	}
	if result.Final != "finished" || result.Usage.InputTokens != 10 || effects != 1 {
		t.Fatalf("telemetry changed execution: %+v effects=%d", result, effects)
	}
	if !strings.Contains(string(result.NativeState), signature) {
		t.Fatalf("telemetry changed checkpoint: %s", result.NativeState)
	}
	projection := safe.Drain(256)
	attempts, observed := 0, 0
	input := 0.0
	for _, r := range projection {
		if r.Kind == "attempt_settled" {
			attempts++
			if r.ProducerAdmitted != (attempts != 1) {
				t.Fatal("admission failure presented as admitted producer")
			}
			if r.Accounting.UsageObserved {
				observed++
				input += r.Accounting.Tokens.Input
			}
			if r.Accounting.KnownCostUSD != nil {
				t.Fatal("default native cost became known")
			}
		}
		if r.Kind == "reconciliation" && (r.Reconciliation == nil || r.Reconciliation.ReportedTokens.Input != 10 || r.Reconciliation.Additive) {
			t.Fatal("parent aggregate double-counted")
		}
	}
	if attempts != 4 || observed != 3 || input != 10 {
		t.Fatalf("safe accounting attempts=%d observed=%d input=%g", attempts, observed, input)
	}
	raw, _ := json.Marshal(projection)
	for _, canary := range []string{signature, "private", "finished", "admission failed", "sink-corruption", "run echo"} {
		if strings.Contains(string(raw), canary) {
			t.Fatalf("safe projection leaked %q", canary)
		}
	}
	t.Logf("AC-TELEMETRY native actual JSON: %s", raw)
}

func TestSafeProactiveCompactionRetainsMainAttempts(t *testing.T) {
	safe, err := telemetry.NewSafeObserver(telemetry.SafeObserverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := telemetry.WithSafeObserver(context.Background(), safe, telemetry.SafeExecution{ExecutionID: "proactive-compaction"})
	if err != nil {
		t.Fatal(err)
	}
	calls, summaries, effects := 0, 0, 0
	stream := func(ctx context.Context, model json.RawMessage, view ai.TranscriptContext, options map[string]any) (*ai.AssistantMessageEventStream, error) {
		message := ai.Message{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "finished"}), Usage: &ai.Usage{Input: 10, Observation: ai.UsageObservation{UsageObserved: true, UsageSource: "explicit"}}}
		if strings.Contains(ai.GetCurrentSystemPrompt(view.Messages()), "Summarize the conversation") {
			summaries++
			message.Content = ai.BlockContent(ai.ContentBlock{Type: "text", Text: "Continue the task; earlier work is verified."})
		} else {
			calls++
			if calls <= 20 {
				message.StopReason = "toolUse"
				message.Content = ai.BlockContent(ai.ContentBlock{Type: "toolCall", ID: fmt.Sprintf("work-%d", calls), Name: "work", Arguments: json.RawMessage(`{}`)})
			}
		}
		return ai.ScriptedStream(message)(ctx, model, view, options)
	}
	limits := agentcore.DefaultLimits()
	limits.MaxTurns, limits.MaxToolCalls, limits.MaxContextTokens = 30, 30, 4000
	compact := agentcore.DefaultCompactionSettings()
	compact.KeepRecentTokens = 1500
	compact.StandaloneSummary = true // the scripted provider answers only the standalone request
	a, err := agentcore.New(agentcore.Config{Model: "fixture", NativeProvider: &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"fixture"}`), Stream: stream}}}, Limits: &limits, Compaction: &compact,
		Tools: agentcore.NewToolSet(agentcore.StringTool{ToolName: "work", Properties: agentcore.StringProperties(), Required: []string{}, Execute: func(context.Context, map[string]string) (string, error) {
			effects++
			return strings.Repeat("x", 900), nil
		}}), Policy: agentcore.NewAllowList("work")})
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.RunNative(ctx, agentcore.NativeRun{Input: []agentcore.Message{{Role: agentcore.RoleUser, Content: "Complete the task."}}})
	if err != nil || calls != 21 || effects != 20 || summaries == 0 {
		t.Fatalf("compaction trigger: calls=%d summaries=%d effects=%d err=%v", calls, summaries, effects, err)
	}
	main, compactAttempts, input := 0, 0, 0.0
	for _, r := range safe.Drain(256) {
		if r.Kind != "attempt_settled" {
			continue
		}
		input += r.Accounting.Tokens.Input
		if r.Category == telemetry.CategoryMain {
			main++
		}
		if r.Category == telemetry.CategoryCompaction {
			compactAttempts++
		}
	}
	if main != calls || compactAttempts != summaries || input != float64(result.Usage.InputTokens) {
		t.Fatalf("proactive compaction lost attempts: main=%d/%d compact=%d/%d input=%g/%d", main, calls, compactAttempts, summaries, input, result.Usage.InputTokens)
	}
}

func TestSafeTerminalNativeSpansReportFailure(t *testing.T) {
	for _, tc := range []struct {
		reason, status, kind string
		withError            bool
	}{
		{"aborted", "cancelled", "request_cancelled", false},
		{"aborted", "cancelled", "request_cancelled", true},
		{"error", "failed", "unknown", false},
		{"error", "failed", "unknown", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			safe, err := telemetry.NewSafeObserver(telemetry.SafeObserverOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, err := telemetry.WithSafeObserver(context.Background(), safe, telemetry.SafeExecution{ExecutionID: "terminal-native"})
			if err != nil {
				t.Fatal(err)
			}
			message := ai.Message{Role: "assistant", StopReason: tc.reason}
			privateError := "private terminal error"
			if tc.withError {
				message.ErrorMessage = &privateError
			}
			a, err := agentcore.New(agentcore.Config{Model: "fixture", NativeProvider: &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"fixture"}`), Stream: ai.ScriptedStream(message)}}}})
			if err != nil {
				t.Fatal(err)
			}
			result, err := a.RunNative(ctx, agentcore.NativeRun{Input: []agentcore.Message{{Role: agentcore.RoleUser, Content: "run"}}})
			if (err != nil) != tc.withError || tc.withError && err.Error() != privateError || result.StopReason != tc.reason {
				t.Fatalf("terminal result changed: %+v %v", result, err)
			}
			spans := 0
			for _, r := range safe.Drain(256) {
				if r.Kind == "span_settled" && (r.SpanKind == "model" || r.SpanKind == "agent") {
					spans++
					if r.Status != tc.status || r.FailureKind != tc.kind {
						t.Errorf("terminal span outcome: %+v", r)
					}
				}
			}
			if spans != 2 {
				t.Fatalf("missing terminal spans: %d", spans)
			}
		})
	}
}
