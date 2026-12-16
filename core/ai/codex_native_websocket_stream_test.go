package ai

import (
	"context"
	"encoding/json"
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
	go func() { done <- p.run(ctx, 0, nil, func(json.RawMessage) (bool, error) { count++; return false, nil }) }()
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
			done <- p.run(ctx, 0, nil, func(json.RawMessage) (bool, error) { t.Error("unexpected event"); return false, nil })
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
			err := p.run(context.Background(), 0, nil, func(json.RawMessage) (bool, error) { t.Error("invalid message admitted"); return false, nil })
			if err == nil || !strings.HasPrefix(err.Error(), "Invalid Codex WebSocket JSON:") {
				t.Fatal(err)
			}
		})
	}
}
