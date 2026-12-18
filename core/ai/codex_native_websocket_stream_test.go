package ai

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCodexWebSocketParserConcurrentDelivery(t *testing.T) {
	p := newCodexWebSocketParser()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	count := 0
	go func() {
		done <- p.run(ctx, 0, codexFirstEvent{}, nil, func(json.RawMessage) (bool, error) { count++; return false, nil })
	}()
	for i := 0; i < 100; i++ {
		p.message([]byte(`{"type":"delta"}`), false)
	}
	p.message([]byte(`{"type":"response.done"}`), false)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if count != 101 {
		t.Fatalf("lost queued messages: %d", count)
	}
}
func TestCodexWebSocketParserCancellationAndMalformed(t *testing.T) {
	t.Run("waiting cancellation", func(t *testing.T) {
		p := newCodexWebSocketParser()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- p.run(ctx, 0, codexFirstEvent{}, nil, func(json.RawMessage) (bool, error) { t.Error("unexpected event"); return false, nil })
		}()
		cancel()
		select {
		case err := <-done:
			if err == nil || err.Error() != "Request was aborted" {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancellation did not wake parser")
		}
	})
	for _, payload := range []string{"{", " null ", "[DONE]"} {
		t.Run(payload, func(t *testing.T) {
			p := newCodexWebSocketParser()
			p.message([]byte(payload), false)
			err := p.run(context.Background(), 0, codexFirstEvent{}, nil, func(json.RawMessage) (bool, error) { t.Error("invalid message admitted"); return false, nil })
			if err == nil || !strings.HasPrefix(err.Error(), "Invalid Codex WebSocket JSON:") {
				t.Fatal(err)
			}
		})
	}
}

// A WebSocket request whose provider sends no event is cut at the first-token
// deadline with a no-response failure, and the socket is closed.
func TestCodexWebSocketParserFirstEventDeadline(t *testing.T) {
	p := newCodexWebSocketParser()
	closed := false
	start := time.Now()
	first := codexFirstEvent{at: start.Add(50 * time.Millisecond), budget: 50 * time.Millisecond}
	err := p.run(context.Background(), 0, first, func() { closed = true }, func(json.RawMessage) (bool, error) { return false, nil })
	var failure *noResponseError
	if !errors.As(err, &failure) || failure.stage != stageFirstEvent || !closed {
		t.Fatalf("err = %v, closed = %v; want a first-event no-response and a closed socket", err, closed)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cut after %s", elapsed)
	}
	if kind := nativeFailureKind(err, false); kind != FailureKindNoResponse {
		t.Fatalf("kind = %q", kind)
	}
}

// After the first event the first-token deadline no longer applies; an
// explicit idle keeps Pi's own error.
func TestCodexEventWaitAfterFirstEvent(t *testing.T) {
	first := codexFirstEvent{at: time.Now().Add(-time.Second), budget: time.Second}
	if wait, failure := codexEventWait(time.Minute, first, true); wait != time.Minute || failure != nil {
		t.Fatalf("explicit idle after the first event = %s, %v", wait, failure)
	}
	if wait, failure := codexEventWait(0, codexFirstEvent{}, true); wait != streamIdleTimeout || failure == nil {
		t.Fatalf("default idle = %s, %v", wait, failure)
	}
}
