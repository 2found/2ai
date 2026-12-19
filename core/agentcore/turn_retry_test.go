package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/2found/2ai/core/ai"
)

// thinkingThenBreak streams reasoning (committing the attempt downstream) and
// then dies, the way a long reasoning turn loses its connection.
func thinkingThenBreak(reasoning string) ai.StreamFn {
	return func(ctx context.Context, _ json.RawMessage, _ ai.TranscriptContext, _ map[string]any) (*ai.AssistantMessageEventStream, error) {
		failed := &ai.Message{Role: "assistant", StopReason: "error", Usage: &ai.Usage{Input: 7, Output: 3},
			Content: ai.BlockContent(ai.ContentBlock{Type: "thinking", Thinking: reasoning})}
		text := "stream ended before completion"
		failed.ErrorMessage = &text
		out := ai.NewAssistantMessageEventStreamFor(ctx)
		out.Push(ai.AssistantMessageEvent{Type: "start", Partial: failed})
		out.Push(ai.AssistantMessageEvent{Type: "thinking_start", ContentIndex: 0, Partial: failed})
		out.Push(ai.AssistantMessageEvent{Type: "thinking_delta", ContentIndex: 0, Delta: reasoning, Partial: failed})
		out.Push(ai.AssistantMessageEvent{Type: "error", Reason: "error", Error: failed})
		out.End()
		return out, nil
	}
}

// A turn that broke after streaming only reasoning ran no tool and showed no
// answer, so it is requested again instead of ending the run. The new request
// does not carry the broken message, and the run reports no error.
func TestFailedTurnAfterReasoningIsRequestedAgain(t *testing.T) {
	var calls int32
	var sent [][]ai.Message
	record := func(inner ai.StreamFn) ai.StreamFn {
		return func(ctx context.Context, m json.RawMessage, v ai.TranscriptContext, o map[string]any) (*ai.AssistantMessageEventStream, error) {
			// What a provider serializes: its conversion drops errored turns.
			var view []ai.Message
			for _, message := range v.Messages() {
				view = append(view, message)
			}
			sent = append(sent, ai.TransformMessages(view, ai.Model{}, nil))
			return inner(ctx, m, v, o)
		}
	}
	stream := record(nativeAttempts(&calls,
		thinkingThenBreak("planning the work"),
		nativeEmit(&ai.Message{Role: "assistant", StopReason: "stop", Usage: &ai.Usage{Input: 9, Output: 2}, Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "done"})}),
	))
	agent, err := New(Config{NativeProvider: nativeCandidate("test", stream), Model: "test", Retry: fastRetry()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	var notes []string
	res, err := promptStream(agent, context.Background(), "go", func(ev StreamEvent) {
		if ev.Type == StreamProgress {
			notes = append(notes, ev.Note)
		}
	})
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if res.Final != "done" || res.StopReason != "stop" {
		t.Fatalf("final = %q stop = %q, want done/stop", res.Final, res.StopReason)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
	if res.Usage.InputTokens != 16 || res.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v, want both requests billed (16/5)", res.Usage)
	}
	for _, message := range sent[1] {
		if message.Role == "assistant" {
			t.Fatalf("the retried request carried the broken turn: %+v", sent[1])
		}
	}
	if len(notes) == 0 || !strings.Contains(notes[len(notes)-1], "asking again") {
		t.Fatalf("progress notes = %q, want a retry note", notes)
	}
	// The transcript with the broken turn in it stays usable.
	if _, err := agent.Prompt(context.Background(), "again"); err == nil {
		t.Fatalf("a third request must reach the provider (and fail there)")
	} else if !strings.Contains(err.Error(), "unexpected stream attempt") {
		t.Fatalf("follow-up prompt failed before the provider: %v", err)
	}
}

// Retries of broken turns share the run's retry budget: a provider that keeps
// breaking ends the run with its error.
func TestFailedTurnRetriesAreBounded(t *testing.T) {
	var calls int32
	stream := nativeAttempts(&calls,
		thinkingThenBreak("a"), thinkingThenBreak("b"), thinkingThenBreak("c"), thinkingThenBreak("d"))
	agent, err := New(Config{NativeProvider: nativeCandidate("test", stream), Model: "test", Retry: fastRetry()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := agent.Prompt(context.Background(), "go"); err == nil || !strings.Contains(err.Error(), "stream ended") {
		t.Fatalf("err = %v, want the stream failure", err)
	}
	if got := atomic.LoadInt32(&calls); got != 3 {
		t.Fatalf("requests = %d, want 3 (MaxAttempts)", got)
	}
}

// A cancelled run is never requested again.
func TestFailedTurnIsNotRetriedAfterCancel(t *testing.T) {
	var calls int32
	ctx, cancel := context.WithCancel(context.Background())
	stream := nativeAttempts(&calls, func(c context.Context, m json.RawMessage, v ai.TranscriptContext, o map[string]any) (*ai.AssistantMessageEventStream, error) {
		cancel()
		return thinkingThenBreak("x")(c, m, v, o)
	}, thinkingThenBreak("y"))
	agent, err := New(Config{NativeProvider: nativeCandidate("test", stream), Model: "test", Retry: fastRetry()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, _ = agent.Prompt(ctx, "go")
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("requests = %d, want 1 after cancel", got)
	}
}

// A turn whose provider stopped answering after its reasoning began is asked
// again from the next rung: a gateway over an upstream out of quota stalled
// each retry of a reader's live chat for a whole idle deadline on the same
// rung. A broken connection (provider_transport) keeps the rung.
func TestStalledTurnIsAskedAgainOnTheNextRung(t *testing.T) {
	message := &ai.Message{Role: "assistant", StopReason: "error", Content: ai.BlockContent(ai.ContentBlock{Type: "thinking", Thinking: "planning"})}
	for _, tc := range []struct {
		kind string
		want int
	}{{ai.FailureKindNoResponse, 1}, {"provider_transport", 0}} {
		ladder := &ai.FallbackLadder{}
		r := &failedTurnRetry{policy: *fastRetry(), ladder: ladder, candidates: 3}
		r.observe(ai.FallbackAttempt{Rung: 0, Outcome: ai.AttemptOutcome{Committed: true}, Failure: errors.New("stalled"), FailureKind: tc.kind})
		if !r.retry(context.Background(), message) {
			t.Fatalf("%s: the turn was not requested again", tc.kind)
		}
		if got := ladder.Rung(); got != tc.want {
			t.Fatalf("%s: next request starts on rung %d, want %d", tc.kind, got, tc.want)
		}
	}
	// The last rung has nowhere to go: the retry stays on it.
	ladder := &ai.FallbackLadder{}
	ladder.Resume(2)
	r := &failedTurnRetry{policy: *fastRetry(), ladder: ladder, candidates: 3}
	r.observe(ai.FallbackAttempt{Rung: 2, Outcome: ai.AttemptOutcome{Committed: true}, Failure: errors.New("stalled"), FailureKind: ai.FailureKindNoResponse})
	if !r.retry(context.Background(), message) || ladder.Rung() != 2 {
		t.Fatalf("last rung: rung %d, want 2", ladder.Rung())
	}
}
