package engine_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/ai"
)

func TestPendingToolSetsConcurrentReaders(t *testing.T) {
	tool := &engine.Tool{Tool: ai.Tool{Name: "tool", Parameters: json.RawMessage(`{"type":"object"}`)},
		Execute: func(context.Context, string, any, func(*engine.ToolResult)) (*engine.ToolResult, error) {
			return &engine.ToolResult{Content: ai.NewBlockList(), Details: engine.NewObject()}, nil
		},
	}
	blocks := []*ai.ContentBlock{}
	for i := 0; i < 32; i++ {
		blocks = append(blocks, &ai.ContentBlock{Type: "toolCall", ID: strconv.Itoa(i), Name: "tool", Arguments: json.RawMessage(`{}`)})
	}
	agent, err := engine.NewAgent(engine.AgentOptions{
		InitialState: engine.InitialState{Tools: []*engine.Tool{tool}},
		AgentConfig: engine.AgentConfig{
			Config: engine.Config{ToolExecution: "sequential", FinishTurn: func(context.Context, *engine.Turn) (string, error) { return "end", nil }},
			StreamFn: func(context.Context, json.RawMessage, ai.TranscriptContext, map[string]any) (*ai.AssistantMessageEventStream, error) {
				s := ai.NewAssistantMessageEventStream()
				s.Push(ai.AssistantMessageEvent{Type: "done", Reason: "stop", Message: &ai.Message{Role: "assistant", Content: ai.BlockReferences(blocks...), StopReason: "stop"}})
				return s, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	retained := map[*engine.ToolCallSet][]string{}
	agent.Subscribe(&engine.Listener{Handle: func(_ context.Context, event engine.Event) error {
		if event.Type == "tool_execution_start" || event.Type == "tool_execution_end" {
			set := agent.State().PendingToolCalls
			retained[set] = set.Values()
		}
		return nil
	}})
	stop := make(chan struct{})
	var readers, ready sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		ready.Add(1)
		go func() {
			defer readers.Done()
			ready.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				set := agent.State().PendingToolCalls
				values := set.Values()
				if len(values) != set.Len() {
					t.Error("retained set changed length")
				}
				for _, id := range values {
					if !set.Has(id) {
						t.Error("retained set lost a member")
					}
				}
				if len(values) > 0 {
					values[0] = "detached"
				}
				if raw, err := json.Marshal(set); err != nil || string(raw) != "{}" {
					t.Error("set JSON changed")
				}
			}
		}()
	}
	ready.Wait()
	err = agent.Prompt(context.Background(), "go")
	close(stop)
	readers.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if len(retained) != 64 {
		t.Fatalf("retained %d sets, want 64", len(retained))
	}
	for set, expected := range retained {
		if !slices.Equal(set.Values(), expected) {
			t.Errorf("retained set changed: %v => %v", expected, set.Values())
		}
	}
}
