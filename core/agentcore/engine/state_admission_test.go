package engine_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/ai"
)

func TestPiStateAdmission(t *testing.T) {
	raw, err := os.ReadFile("testdata/pi-state-admission.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		UpstreamCommit string
		Constructors   []struct {
			Input struct {
				Head, Tools, Stream string
				Policy              bool
			}
			Expected json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.UpstreamCommit != "eeac84ca92498ac18b6832754d01aef1d3c5f654" || len(fixture.Constructors) != 96 {
		t.Fatal("unexpected state admission coverage")
	}
	model := json.RawMessage(`{"id":"test","api":"test","provider":"test"}`)
	message := func(role string, timestamp int64) *ai.Message {
		return &ai.Message{Role: role, Content: ai.TextContent("go"), Timestamp: timestamp}
	}
	for _, tc := range fixture.Constructors {
		if tc.Input.Stream == "default" {
			continue // there is no process-wide default stream
		}
		t.Run(fmt.Sprintf("construct/%s/%s/%t/%s", tc.Input.Head, tc.Input.Tools, tc.Input.Policy, tc.Input.Stream), func(t *testing.T) {
			input := tc.Input
			tool := &engine.Tool{Tool: ai.Tool{Name: "echo", Description: "tool", Parameters: json.RawMessage(`{"type":"object"}`)}}
			initial := engine.InitialState{Model: model}
			if input.Policy {
				initial.SystemPrompt = "policy"
			}
			if input.Head == "null" {
				initial.Messages = []*ai.Message{nil}
			} else if input.Head != "empty" {
				initial.Messages = []*ai.Message{message(input.Head, 1)}
			}
			switch input.Tools {
			case "one":
				initial.Tools = []*engine.Tool{tool}
			case "null":
				initial.Tools = []*engine.Tool{nil}
			case "one_null":
				initial.Tools = []*engine.Tool{tool, nil}
			}
			fn := func(context.Context, json.RawMessage, ai.TranscriptContext, map[string]any) (*ai.AssistantMessageEventStream, error) {
				t.Fatal("unexpected stream")
				return nil, nil
			}
			options := engine.AgentOptions{InitialState: initial}
			if input.Stream == "explicit" {
				options.StreamFn = fn
			}
			var problem, state any
			func() {
				defer func() {
					if failure := recover(); failure != nil {
						problem = fmt.Sprint("panic: ", failure)
					}
				}()
				agent, err := engine.NewAgent(options)
				if err != nil {
					problem = err.Error()
					return
				}
				snapshot := agent.State()
				names := []string{}
				for _, tool := range snapshot.Tools.Values() {
					names = append(names, tool.Name)
				}
				state = map[string]any{"messages": snapshot.Messages.Values(), "tools": names, "model": snapshot.Model}
			}()
			assertStateListJSON(t, map[string]any{"error": problem, "state": state}, tc.Expected)
		})
	}
}
