package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A buffered (non-streamed) completion is not subject to the stream idle
// deadline: its body is a single document. This server holds the response
// body back for three deadlines after the headers, which would cut a streamed
// request, and the request still succeeds.
func TestStreamIdleDoesNotApplyToANonStreamedRequest(t *testing.T) {
	defer SetStreamIdleTimeoutForTest(100 * time.Millisecond)()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`[{"choices":[{"index":0,"delta":{"content":"buffered"},"finish_reason":"stop"}]}]`))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"id": "m", "api": "openai-completions", "provider": "openai", "baseUrl": server.URL, "maxTokens": 100, "contextWindow": 1000, "input": []string{"text"}})
	options := OpenAICompletionsStreamOptions{
		Options: json.RawMessage(`{"apiKey":"k","maxRetries":0}`),
		Now:     func() int64 { return 1 },
		OnPayload: func(_ context.Context, payload, _ json.RawMessage) (json.RawMessage, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(payload, &fields); err != nil {
				return nil, err
			}
			fields["stream"] = json.RawMessage(`false`)
			delete(fields, "stream_options")
			return json.Marshal(fields)
		},
	}
	message, err := StreamOpenAICompletions(ctx, raw, TranscriptContext{}, options).Result(ctx)
	if err != nil || message == nil || message.StopReason == "error" {
		t.Fatalf("non-streamed request failed: %v %+v", err, message)
	}
	if text := message.Content.Blocks.Values(); len(text) == 0 || text[0].Text != "buffered" {
		t.Fatalf("content = %+v", text)
	}
}

// A buffered request has no watch, and a nil watch leaves its body alone.
func TestNilStreamWatchIsTransparent(t *testing.T) {
	var watch *streamWatch
	body := http.NoBody
	if got := watch.body(body); got != body {
		t.Fatal("a nil watch must return the body unchanged")
	}
	if err := watch.err(nil); err != nil {
		t.Fatalf("a nil watch cut nothing, got %v", err)
	}
	watch.stop()
}

// The SSE scan counts a field line as an event and a comment or a blank line
// as none, across reads that split a line anywhere.
func TestStreamWatchScanCountsEventsNotComments(t *testing.T) {
	for _, tc := range []struct {
		name   string
		reads  []string
		events []bool
	}{
		{"keepalive comments", []string{": keepalive\n\n", ": keepalive\n\n"}, []bool{false, false}},
		{"data line", []string{"data: {}\n\n"}, []bool{true}},
		{"comment split mid-line", []string{": keep", "alive\n", "\n"}, []bool{false, false, false}},
		{"event after comment", []string{": keepalive\n\nevent: ping\n"}, []bool{true}},
		{"data split after its first byte", []string{"d", "ata: {}\n\n"}, []bool{true, false}},
		{"crlf framing", []string{": x\r\n\r\n", "data: 1\r\n\r\n"}, []bool{false, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &streamWatch{sse: true}
			for i, read := range tc.reads {
				if got := w.scan([]byte(read)); got != tc.events[i] {
					t.Fatalf("read %d %q: event = %v, want %v", i, read, got, tc.events[i])
				}
			}
		})
	}
	if w := (&streamWatch{}); !w.scan([]byte{0}) || w.scan(nil) {
		t.Fatal("a body that is not SSE counts any byte, and only a byte")
	}
}
