package ai

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func nativeFactoryServeAnswer(w http.ResponseWriter, api string) {
	w.Header().Set("Content-Type", "text/event-stream")
	if api == "anthropic-messages" {
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"answer\",\"model\":\"fixture\",\"usage\":{\"input_tokens\":2,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\nevent: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	} else if api == "openai-completions" {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n")
	} else {
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"message\",\"id\":\"msg_1\",\"content\":[{\"type\":\"output_text\",\"text\":\"answer\"}]}}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"answer\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2,\"output_tokens\":3}}}\n\n")
	}
}
func nativeFactoryModel(api, provider, endpoint string) *Object {
	return NewObject(Property{Name: "id", Value: "fixture"}, Property{Name: "name", Value: "Fixture"}, Property{Name: "api", Value: api}, Property{Name: "provider", Value: provider}, Property{Name: "baseUrl", Value: endpoint}, Property{Name: "reasoning", Value: false}, Property{Name: "input", Value: NewArray("text")}, Property{Name: "maxTokens", Value: 100}, Property{Name: "contextWindow", Value: 1000}, Property{Name: "cost", Value: NewObject(Property{Name: "input", Value: 1}, Property{Name: "output", Value: 2}, Property{Name: "cacheRead", Value: 0}, Property{Name: "cacheWrite", Value: 0})})
}

func mustFactoryJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
