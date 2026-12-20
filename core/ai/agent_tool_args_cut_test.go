package ai_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/2found/2ai/core/agentcore"
)

type recordingTool struct {
	name   string
	params map[string]any
	mu     *sync.Mutex
	calls  *[]string
}

func (t recordingTool) Name() string { return t.name }
func (t recordingTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{Name: t.name, Description: "write one document", Parameters: t.params}
}
func (t recordingTool) Run(_ context.Context, args string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	*t.calls = append(*t.calls, args)
	return `{"ok":true}`, nil
}

// The librarian's run on the hub (2026-12-20): the gateway ended a response
// with finish_reason "tool_calls" while data-pool_write's arguments were cut
// after the required keys. The tool ran with {"action","request_id"} and
// answered "pool is required" nine times. The cut call must never run; the
// model is told to send it again, and its complete call runs whole.
func TestNativeAgentNeverRunsAToolCallWithCutArguments(t *testing.T) {
	const full = `{"action":"upsert","request_id":"gap-05bc8a33f0-1","pool":"lohi-public","id":"gap-05bc8a33f0","content":"Bạn có 7 ngày để yêu cầu hoàn tiền."}`
	sse := func(chunks ...string) string {
		var b strings.Builder
		for _, chunk := range chunks {
			b.WriteString("data: " + chunk + "\n\n")
		}
		return b.String() + "data: [DONE]\n\n"
	}
	call := func(id, args, finish string) string {
		choice := map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": id, "type": "function", "function": map[string]any{"name": "data-pool_write", "arguments": args},
		}}}}
		if finish != "" {
			choice["finish_reason"] = finish
		}
		raw, _ := json.Marshal(map[string]any{"choices": []any{choice}})
		return string(raw)
	}
	var requests atomic.Int32
	var sawRetryNote atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, m := range body.Messages {
			if text, _ := json.Marshal(m.Content); m.Role == "tool" && strings.Contains(string(text), "Re-issue the tool call with complete arguments") {
				sawRetryNote.Store(true)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch requests.Add(1) {
		case 1:
			_, _ = w.Write([]byte(sse(call("call_1", `{"action":"upsert","request_id":"gap-05bc8a33f0-1"`, ""), call("call_1", `,"pool":"lohi-pu`, "tool_calls"))))
		case 2:
			_, _ = w.Write([]byte(sse(call("call_2", full, "tool_calls"))))
		default:
			_, _ = w.Write([]byte(sse(`{"choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}`)))
		}
	}))
	defer srv.Close()

	var mu sync.Mutex
	var calls []string
	params := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"action", "request_id"}, "properties": map[string]any{
		"action": map[string]any{"type": "string", "enum": []any{"upsert", "remove", "append"}}, "pool": map[string]any{"type": "string"},
		"id": map[string]any{"type": "string"}, "request_id": map[string]any{"type": "string"}, "content": map[string]any{"type": "string"},
	}}
	agent, err := agentcore.New(agentcore.Config{
		NativeProvider: nativeIntegrationProvider(t, srv.URL),
		Model:          "m",
		Policy:         agentcore.NewAllowList("data-pool_write"),
		Tools:          agentcore.NewToolSet(recordingTool{name: "data-pool_write", params: params, mu: &mu, calls: &calls}),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Prompt(context.Background(), "write the gap")
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("tool ran %d times with %q, want once with the complete call", len(calls), calls)
	}
	var got, want map[string]any
	_ = json.Unmarshal([]byte(calls[0]), &got)
	_ = json.Unmarshal([]byte(full), &want)
	if len(got) != len(want) || got["pool"] != "lohi-public" || got["id"] != "gap-05bc8a33f0" || got["content"] != want["content"] {
		t.Fatalf("tool ran with %s, want %s", calls[0], full)
	}
	if !sawRetryNote.Load() {
		t.Fatal("the model was not told its cut call did not run")
	}
	if result.Final != "done" || requests.Load() != 3 {
		t.Fatalf("final=%q requests=%d, want done/3", result.Final, requests.Load())
	}
}
