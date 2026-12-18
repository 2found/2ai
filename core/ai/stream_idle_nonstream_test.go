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

// watchStreamBody leaves a body alone when no deadline is asked for.
func TestWatchStreamBodyWithoutDeadlineIsTransparent(t *testing.T) {
	body := http.NoBody
	if got := watchStreamBody(body, 0, func(error) {}); got != body {
		t.Fatal("a zero deadline must return the body unchanged")
	}
}
