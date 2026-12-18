package ai_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/ai/protocol"
)

const idleTestDeadline = 150 * time.Millisecond

// Every streamed provider path shares one idle mechanism, so these tests drive
// it through the OpenAI-compatible path the incident used and through the
// Anthropic path, the two with distinct readers.

func sseChunk(delta string) string {
	return `data: {"choices":[{"index":0,"delta":{` + delta + `}}]}` + "\n\n"
}

const sseDone = `data: {"choices":[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"

// stallingServer answers 200 with SSE headers, writes the preamble if any, and
// then sends nothing until the client gives up: the gateway of the incident.
func stallingServer(t *testing.T, preamble string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if preamble != "" {
			_, _ = w.Write([]byte(preamble))
		}
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}))
}

func answeringServer(t *testing.T, answer string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunk(`"content":"`+answer+`"`) + sseDone))
	}))
}

func idleCandidate(t *testing.T, url string) ai.FallbackCandidate {
	t.Helper()
	client, err := ai.NewNativeClient(ai.ClientSpec{Name: "openai", APIKey: "key", BaseURL: url})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("m", 100000)
	if err != nil {
		t.Fatal(err)
	}
	return candidate
}

func idleAgent(t *testing.T, retry int, urls ...string) *agentcore.Agent {
	t.Helper()
	provider := &ai.FallbackProvider{}
	for _, url := range urls {
		provider.Candidates = append(provider.Candidates, idleCandidate(t, url))
	}
	// The agent's policy governs both the per-rung attempts and the turn retry.
	turnRetry := agentcore.RetryPolicy{MaxAttempts: retry, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}
	agent, err := agentcore.New(agentcore.Config{NativeProvider: provider, Model: "m", Retry: &turnRetry})
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func idlePrompt(t *testing.T, agent *agentcore.Agent) (agentcore.RunResult, error, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	start := time.Now()
	result, err := agent.Prompt(ctx, "hello")
	return result, err, time.Since(start)
}

// A gateway that sends headers and then nothing is cut at the idle deadline,
// retried on its rung, and the next rung answers. Before the idle deadline the
// request waited for the run's own cap and the fallback was never tried.
func TestStreamIdleStallFallsBackToTheNextRung(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(idleTestDeadline)()
	var stalled, answered atomic.Int32
	primary := stallingServer(t, "", &stalled)
	defer primary.Close()
	fallback := answeringServer(t, "rescued", &answered)
	defer fallback.Close()

	result, err, elapsed := idlePrompt(t, idleAgent(t, 2, primary.URL, fallback.URL))
	if err != nil || result.Final != "rescued" {
		t.Fatalf("final=%q err=%v after %s (stalled=%d answered=%d)", result.Final, err, elapsed, stalled.Load(), answered.Load())
	}
	if stalled.Load() != 2 || answered.Load() != 1 {
		t.Fatalf("primary requests = %d (want its 2 attempts), fallback = %d (want 1)", stalled.Load(), answered.Load())
	}
	if elapsed > 5*time.Second {
		t.Fatalf("took %s; the stall was not cut at the %s idle deadline", elapsed, idleTestDeadline)
	}
}

// One byte of reasoning does not save a stalled stream, and the turn that
// broke after it started (nothing shown, no tool run) is requested again by
// the turn retry, the same path a stream cut mid-reasoning takes.
func TestStreamIdleStallAfterReasoningAsksTheTurnAgain(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(idleTestDeadline)()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			_, _ = w.Write([]byte(sseChunk(`"reasoning_content":"thinking"`)))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(sseChunk(`"content":"second try"`) + sseDone))
	}))
	defer server.Close()

	result, err, elapsed := idlePrompt(t, idleAgent(t, 2, server.URL))
	if err != nil || result.Final != "second try" || calls.Load() != 2 {
		t.Fatalf("final=%q err=%v calls=%d after %s", result.Final, err, calls.Load(), elapsed)
	}
}

// A stream that already showed answer text is never replayed: the run ends
// with the failure, the text is not requested again and no rung is tried.
func TestStreamIdleStallAfterAnswerTextIsNotReplayed(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(idleTestDeadline)()
	var stalled, answered atomic.Int32
	primary := stallingServer(t, sseChunk(`"content":"half an ans"`), &stalled)
	defer primary.Close()
	fallback := answeringServer(t, "duplicate", &answered)
	defer fallback.Close()

	result, err, _ := idlePrompt(t, idleAgent(t, 3, primary.URL, fallback.URL))
	if stalled.Load() != 1 || answered.Load() != 0 {
		t.Fatalf("requests: primary=%d fallback=%d; text already shown must not be requested again", stalled.Load(), answered.Load())
	}
	if strings.Contains(result.Final, "duplicate") || (err == nil && result.StopReason != "error") {
		t.Fatalf("final=%q stop=%q err=%v", result.Final, result.StopReason, err)
	}
}

// The failure is the same class as a header timeout: a transport timeout that
// the retry classifier treats as transient.
func TestStreamIdleFailureIsTransient(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(idleTestDeadline)()
	var calls atomic.Int32
	server := stallingServer(t, "", &calls)
	defer server.Close()
	candidate := idleCandidate(t, server.URL)
	ctx, capture := ai.WithNativeProviderFailure(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stream, err := candidate.Stream(ctx, candidate.Model, ai.TranscriptContext{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	message, err := stream.Result(ctx)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stalled stream returned after %s", elapsed)
	}
	if err == nil && (message == nil || message.StopReason != "error") {
		t.Fatalf("stalled stream ended without an error: %+v", message)
	}
	failure := capture.Failure()
	var timeout net.Error
	var provider *protocol.ProviderError
	if failure == nil || !(errors.As(failure, &provider) || errors.As(failure, &timeout)) || !protocol.IsRetryable(failure) {
		t.Fatalf("idle failure %v is not classified transient", failure)
	}
	if kind := capture.Kind(); kind != ai.FailureKindNoResponse {
		t.Fatalf("failure kind = %q, want %s", kind, ai.FailureKindNoResponse)
	}
}

// A slow stream that keeps sending is never cut, however long it runs in
// total: every event resets the clock. The gaps between events sit just under
// the deadline; the comments between them neither help nor hurt.
func TestStreamIdleSlowButAliveStreamIsNotCut(t *testing.T) {
	deadline := 500 * time.Millisecond
	defer ai.SetStreamIdleTimeoutForTest(deadline)()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flush := w.(http.Flusher).Flush
		gap := (deadline - 150*time.Millisecond) / 2
		for i := 0; i < 6; i++ {
			time.Sleep(gap)
			fmt.Fprint(w, ": keep-alive\n\n")
			flush()
			time.Sleep(gap)
			if i%2 == 1 {
				fmt.Fprint(w, sseChunk(fmt.Sprintf(`"content":"part%d "`, i)))
			} else {
				fmt.Fprint(w, "event: ping\ndata: {}\n\n")
			}
			flush()
		}
		_, _ = w.Write([]byte(sseChunk(`"content":"end"`) + sseDone))
	}))
	defer server.Close()

	start := time.Now()
	result, err, elapsed := idlePrompt(t, idleAgent(t, 1, server.URL))
	if err != nil || result.Final != "part1 part3 part5 end" || calls.Load() != 1 {
		t.Fatalf("final=%q err=%v calls=%d", result.Final, err, calls.Load())
	}
	if elapsed < 3*deadline || time.Since(start) < 3*deadline {
		t.Fatalf("stream finished in %s; the test did not outlast several deadlines", elapsed)
	}
}

// The Anthropic reader is a separate implementation; it gets the same deadline.
func TestStreamIdleAnthropicStallIsCut(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(idleTestDeadline)()
	var calls atomic.Int32
	server := stallingServer(t, "event: ping\ndata: {\"type\":\"ping\"}\n\n", &calls)
	defer server.Close()
	client, err := ai.NewNativeClient(ai.ClientSpec{Name: "anthropic", APIKey: "key", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("claude-sonnet-4-5", 100000)
	if err != nil {
		t.Fatal(err)
	}
	ctx, capture := ai.WithNativeProviderFailure(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stream, err := candidate.Stream(ctx, candidate.Model, ai.TranscriptContext{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, _ = stream.Result(ctx)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stalled anthropic stream returned after %s", elapsed)
	}
	if failure := capture.Failure(); failure == nil || !protocol.IsRetryable(failure) || capture.Kind() != ai.FailureKindNoResponse {
		t.Fatalf("anthropic idle failure %v kind %q is not transient", failure, capture.Kind())
	}
}
