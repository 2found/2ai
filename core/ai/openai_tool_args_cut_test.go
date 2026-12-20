package ai

import (
	"context"
	"encoding/json"
	"testing"
)

// completionsEnd streams chunks through a completions accumulator and returns
// the final assistant message.
func completionsEnd(t *testing.T, chunks ...string) *Message {
	t.Helper()
	stream := NewAssistantMessageEventStream()
	acc := newCompletionsAccumulator(completionsModel{ID: "deepseek-v4.1-flash", Provider: "openai"}, OpenAICompletionsCompat{SupportsFinishReason: true}, nil, stream, 1)
	go func() {
		acc.start()
		for _, chunk := range chunks {
			if err := acc.chunk(json.RawMessage(chunk)); err != nil {
				acc.fail(err.Error(), false)
				return
			}
		}
		acc.finish(context.Background())
	}()
	var final *Message
	for {
		event, ok, err := stream.Next(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		switch event.Type {
		case "done":
			final = event.Message
		case "error":
			final = event.Error
		}
	}
	if final == nil {
		t.Fatal("stream ended without a final message")
	}
	return final
}

func toolCallChunk(id, name, args string, finish string) string {
	call := map[string]any{"index": 0, "function": map[string]any{"arguments": args}}
	if id != "" {
		call["id"], call["type"] = id, "function"
		call["function"].(map[string]any)["name"] = name
	}
	choice := map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{call}}}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	raw, _ := json.Marshal(map[string]any{"id": "chatcmpl-1", "choices": []any{choice}})
	return string(raw)
}

// Live 2026-12-20 (librarian on the hub, DeepSeek behind a gateway): a
// response ended with finish_reason "tool_calls" while a call's arguments were
// still open. The accumulator repaired the cut JSON, so data-pool_write ran
// with {"action","request_id"} ("pool is required", nine times) and task
// update ran with no id ("not found"). A call whose arguments are not one
// complete JSON value is a truncated response, never a call to run.
func TestCompletionsCutToolArgumentsAreATruncatedResponse(t *testing.T) {
	cases := map[string][]string{
		"data-pool write cut after the required keys": {
			toolCallChunk("call_1", "data-pool_write", "", ""),
			toolCallChunk("", "", `{"action":"upsert","request_id":"gap-05bc8a33f0-1"`, ""),
			toolCallChunk("", "", `,"pool":"lohi-pu`, "tool_calls"),
		},
		"task update cut inside the id": {
			toolCallChunk("call_2", "task", `{"op":"update","id":"01a27a1b-e39e-`, "tool_calls"),
		},
		"cut on a stop finish": {
			toolCallChunk("call_3", "task", `{"op":"update",`, "stop"),
		},
	}
	for name, chunks := range cases {
		t.Run(name, func(t *testing.T) {
			final := completionsEnd(t, chunks...)
			if final.StopReason != "length" {
				t.Fatalf("stopReason = %q, want length (the call must not run with repaired arguments)", final.StopReason)
			}
			if final.RawStopReason == nil || *final.RawStopReason == "" {
				t.Fatal("the provider's own finish_reason must stay recorded")
			}
		})
	}
}

func TestCompletionsCompleteToolArgumentsStillRun(t *testing.T) {
	full := `{"action":"upsert","request_id":"gap-05bc8a33f0-1","pool":"lohi-public","id":"gap-05bc8a33f0","content":"Bạn có 7 ngày\nđể yêu cầu hoàn tiền."}`
	cases := map[string]struct {
		chunks []string
		want   string
	}{
		"split across chunks": {
			chunks: []string{
				toolCallChunk("call_1", "data-pool_write", "", ""),
				toolCallChunk("", "", full[:30], ""),
				toolCallChunk("", "", full[30:], "tool_calls"),
			},
			want: full,
		},
		"no arguments at all": {
			chunks: []string{toolCallChunk("call_2", "data-pool_pools", "", "tool_calls")},
			want:   `{}`,
		},
		"whitespace around the object": {
			chunks: []string{toolCallChunk("call_3", "task", " {\"op\":\"list\"}\n", "tool_calls")},
			want:   `{"op":"list"}`,
		},
		// A gateway that repeats the whole object keeps the first, as before.
		"object sent twice": {
			chunks: []string{toolCallChunk("call_4", "task", `{"op":"list"}{"op":"list"}`, "tool_calls")},
			want:   `{"op":"list"}`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			final := completionsEnd(t, tc.chunks...)
			if final.StopReason != "toolUse" {
				t.Fatalf("stopReason = %q, want toolUse", final.StopReason)
			}
			var got, want any
			block := final.Content.Blocks.Values()[0]
			if err := json.Unmarshal(block.Arguments, &got); err != nil {
				t.Fatal(err)
			}
			_ = json.Unmarshal([]byte(tc.want), &want)
			gotRaw, _ := json.Marshal(got)
			wantRaw, _ := json.Marshal(want)
			if string(gotRaw) != string(wantRaw) {
				t.Fatalf("arguments = %s, want %s", gotRaw, wantRaw)
			}
		})
	}
}

func TestToolArgumentsCut(t *testing.T) {
	for text, want := range map[string]bool{
		"":                          false,
		"  \n":                      false,
		`{}`:                        false,
		`{"a":1}`:                   false,
		` {"a":"x"} `:               false,
		`{"a":1}{"a":1}`:            false,
		`{`:                         true,
		`{"a":"x`:                   true,
		`{"a":"x",`:                 true,
		`{"a":"x","b":`:             true,
		`{"a":["x",`:                true,
		`{"op":"update","id":"01a`:  true,
		`{"a":"x\`:                  true,
		`{"a":"x"`:                  true,
		`{"a":"x"}` + "\n" + `{"b"`: false,
	} {
		if got := toolArgumentsCut(text); got != want {
			t.Errorf("toolArgumentsCut(%q) = %v, want %v", text, got, want)
		}
	}
}
