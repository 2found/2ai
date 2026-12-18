package ai_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/core/ai/protocol"
)

// The first-token deadline bounds a streamed request from sending it to its
// first stream event, response headers included. These tests shrink only that
// deadline: the idle deadline stays at its 120 s default, so a request that
// is not cut by the first-token deadline outlasts the test.

const firstTokenTestDeadline = 150 * time.Millisecond

// silentServer accepts the request and never answers: no status line, no
// headers. It is the gateway that holds its headers until an upstream that
// never starts (CLIProxyAPI sends headers with the upstream's first chunk).
func silentServer(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
		}
	}))
}

// keepaliveServer sends its headers, then the preamble, then an SSE comment
// every 30 ms and never an event: a gateway's keep-alive over a stalled
// upstream (CLIProxyAPI streaming.keepalive-seconds).
func keepaliveServer(t *testing.T, preamble string, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(preamble))
		w.(http.Flusher).Flush()
		tick := time.NewTicker(30 * time.Millisecond)
		defer tick.Stop()
		deadline := time.After(20 * time.Second)
		for {
			select {
			case <-r.Context().Done():
				return
			case <-deadline:
				return
			case <-tick.C:
				if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		}
	}))
}

// streamOnce runs one request on a candidate and returns its failure capture.
func streamOnce(t *testing.T, ctx context.Context, candidate ai.FallbackCandidate) (*ai.NativeProviderFailure, time.Duration) {
	t.Helper()
	ctx, capture := ai.WithNativeProviderFailure(ctx)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	start := time.Now()
	stream, err := candidate.Stream(ctx, candidate.Model, ai.TranscriptContext{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	message, err := stream.Result(ctx)
	elapsed := time.Since(start)
	if err == nil && (message == nil || message.StopReason != "error") {
		t.Fatalf("stalled request ended without an error after %s: %+v", elapsed, message)
	}
	return capture, elapsed
}

func assertNoResponse(t *testing.T, capture *ai.NativeProviderFailure, elapsed time.Duration) {
	t.Helper()
	if elapsed > 5*time.Second {
		t.Fatalf("stalled request returned after %s; the %s first-token deadline did not cut it", elapsed, firstTokenTestDeadline)
	}
	if kind := capture.Kind(); kind != ai.FailureKindNoResponse {
		t.Fatalf("failure kind = %q, want %q (failure %v)", kind, ai.FailureKindNoResponse, capture.Failure())
	}
	if failure := capture.Failure(); failure == nil || !protocol.IsRetryable(failure) {
		t.Fatalf("no-response failure %v is not transient", failure)
	}
}

// A gateway that accepts the request and never answers, not even headers, is
// cut at the first-token deadline. Before it the header wait was bounded only
// by the transport's 600 s request timeout, which equals a run.
func TestFirstTokenNoHeadersIsCut(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	var calls atomic.Int32
	server := silentServer(t, &calls)
	defer server.Close()
	capture, elapsed := streamOnce(t, context.Background(), idleCandidate(t, server.URL))
	assertNoResponse(t, capture, elapsed)
	if failure := capture.Failure(); !strings.Contains(failure.Error(), "sent no response within") {
		t.Fatalf("failure %q does not say the provider sent no response", failure)
	}
}

// A gateway that sends its 200 and then no event is cut at the first-token
// deadline, not at the (much longer) idle deadline.
func TestFirstTokenHeadersButNoEventIsCut(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	var calls atomic.Int32
	server := stallingServer(t, "", &calls)
	defer server.Close()
	capture, elapsed := streamOnce(t, context.Background(), idleCandidate(t, server.URL))
	assertNoResponse(t, capture, elapsed)
	if failure := capture.Failure(); !strings.Contains(failure.Error(), "sent no event within") {
		t.Fatalf("failure %q does not say the provider sent no event", failure)
	}
}

// SSE comments are a gateway's keep-alive, not an answer: a stream of them
// with no event is still cut at the first-token deadline.
func TestFirstTokenKeepaliveCommentsAreNotAnAnswer(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	var calls atomic.Int32
	server := keepaliveServer(t, "", &calls)
	defer server.Close()
	capture, elapsed := streamOnce(t, context.Background(), idleCandidate(t, server.URL))
	assertNoResponse(t, capture, elapsed)
}

// The live incident (2026-12-18): the gateway streamed the first tokens, the
// upstream stalled, and the gateway kept the stream alive with a comment every
// 15 s, so the idle watch (which counted any byte) never fired and the run
// waited for its 10-minute cap. Comments no longer reset the idle clock: the
// stall is cut, and a turn that had shown only reasoning is asked again.
func TestStreamIdleKeepaliveOverAStalledUpstreamIsCut(t *testing.T) {
	defer ai.SetStreamIdleTimeoutForTest(300 * time.Millisecond)()
	var calls atomic.Int32
	stalled := keepaliveServer(t, sseChunk(`"reasoning_content":"thinking"`), &calls)
	defer stalled.Close()
	var answered atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answered.Add(1) == 1 {
			stalled.Config.Handler.ServeHTTP(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunk(`"content":"second try"`) + sseDone))
	}))
	defer server.Close()

	result, err, elapsed := idlePrompt(t, idleAgent(t, 2, server.URL))
	if err != nil || result.Final != "second try" || answered.Load() != 2 {
		t.Fatalf("final=%q err=%v requests=%d after %s", result.Final, err, answered.Load(), elapsed)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("took %s; keep-alive comments held the stalled stream", elapsed)
	}
}

// A provider that does not answer is retried once on its rung, not for the
// rung's whole budget: each attempt costs a full deadline. Then the next
// rung answers.
func TestFirstTokenNoResponseRetriesOnceThenFallsBack(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	var silent, answered atomic.Int32
	primary := silentServer(t, &silent)
	defer primary.Close()
	fallback := answeringServer(t, "rescued", &answered)
	defer fallback.Close()

	result, err, elapsed := idlePrompt(t, idleAgent(t, 3, primary.URL, fallback.URL))
	if err != nil || result.Final != "rescued" {
		t.Fatalf("final=%q err=%v after %s (primary=%d fallback=%d)", result.Final, err, elapsed, silent.Load(), answered.Load())
	}
	if silent.Load() != 2 || answered.Load() != 1 {
		t.Fatalf("primary requests = %d (want 2: one retry), fallback = %d (want 1)", silent.Load(), answered.Load())
	}
	if elapsed > 5*time.Second {
		t.Fatalf("took %s", elapsed)
	}
}

// A slow first token within the deadline is not cut, and the deadline ends at
// the first event: a stream that then runs longer than the deadline in total
// is never cut by it.
func TestFirstTokenSlowButWithinTheDeadlineIsNotCut(t *testing.T) {
	deadline := 400 * time.Millisecond
	defer ai.SetFirstTokenTimeoutForTest(deadline)()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(deadline / 2) // the gateway holds its headers, as CLIProxyAPI does
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 4; i++ {
			fmt.Fprint(w, sseChunk(fmt.Sprintf(`"content":"p%d "`, i)))
			w.(http.Flusher).Flush()
			time.Sleep(deadline / 2)
		}
		_, _ = w.Write([]byte(sseChunk(`"content":"end"`) + sseDone))
	}))
	defer server.Close()
	result, err, elapsed := idlePrompt(t, idleAgent(t, 1, server.URL))
	if err != nil || result.Final != "p0 p1 p2 p3 end" || calls.Load() != 1 {
		t.Fatalf("final=%q err=%v calls=%d after %s", result.Final, err, calls.Load(), elapsed)
	}
	if elapsed < 2*deadline {
		t.Fatalf("finished in %s; the stream did not outlast the deadline", elapsed)
	}
}

// A host sets the deadline per client, and a context deadline wins over the
// client's; a negative value turns it off.
func TestFirstTokenTimeoutHostOverrides(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseChunk(`"content":"late"`) + sseDone))
	}))
	defer server.Close()
	candidate := func(d time.Duration) ai.FallbackCandidate {
		client, err := ai.NewNativeClient(ai.ClientSpec{Name: "openai", APIKey: "key", BaseURL: server.URL, FirstTokenTimeout: d})
		if err != nil {
			t.Fatal(err)
		}
		c, err := client.Candidate("m", 100000)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	answers := func(ctx context.Context, c ai.FallbackCandidate) bool {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		stream, err := c.Stream(ctx, c.Model, ai.TranscriptContext{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		message, err := stream.Result(ctx)
		return err == nil && message != nil && message.StopReason != "error"
	}
	if answers(context.Background(), candidate(0)) {
		t.Fatal("the default deadline did not cut a 400 ms first token")
	}
	if !answers(context.Background(), candidate(5*time.Second)) {
		t.Fatal("a client deadline of 5 s cut a 400 ms first token")
	}
	if !answers(context.Background(), candidate(-1)) {
		t.Fatal("a negative client deadline did not turn the deadline off")
	}
	if answers(ai.WithFirstTokenTimeout(context.Background(), 100*time.Millisecond), candidate(5*time.Second)) {
		t.Fatal("a context deadline did not win over the client's")
	}
}

// The Anthropic transport is a separate implementation; it gets the same
// deadline.
func TestFirstTokenAnthropicNoHeadersIsCut(t *testing.T) {
	defer ai.SetFirstTokenTimeoutForTest(firstTokenTestDeadline)()
	var calls atomic.Int32
	server := silentServer(t, &calls)
	defer server.Close()
	client, err := ai.NewNativeClient(ai.ClientSpec{Name: "anthropic", APIKey: "key", BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := client.Candidate("claude-sonnet-4-5", 100000)
	if err != nil {
		t.Fatal(err)
	}
	capture, elapsed := streamOnce(t, context.Background(), candidate)
	assertNoResponse(t, capture, elapsed)
}
