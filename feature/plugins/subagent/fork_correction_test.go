package subagent_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/feature/plugins/subagent"
)

// forkParent is a parent agent allowed to spawn, whose tools a test drives
// through the native tool host the way a consuming runtime does.
func forkParent(t *testing.T, settings subagent.Plugin) *agentcore.Agent {
	t.Helper()
	a, err := agentcore.New(agentcore.Config{NativeProvider: nativeProvider(ai.ScriptedStream()), Model: "test", Policy: agentcore.NewAllowList(subagent.ToolSpawnSubagent), Extensions: []agentcore.ExtensionFactory{settings}})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func executeSpawn(t *testing.T, ctx context.Context, host *agentcore.ToolHost, args string) agentcore.ToolOutcome {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"toolCallId": "call", "toolName": subagent.ToolSpawnSubagent, "args": json.RawMessage(args)})
	_, audit, err := host.Execute(ctx, params, nil)
	if err != nil {
		t.Fatal(err)
	}
	return audit
}

// A host fork runner receives the child's original native checkpoint on a
// schema correction, never a transcript rebuilt from display-only messages.
func TestSchemaCorrectionPassesOriginalNativeCheckpoint(t *testing.T) {
	const opaque = `{"messages":[{"role":"assistant","opaque":"preserve-me"}]}`
	calls := 0
	settings := subagent.Plugin{RunFork: func(_ context.Context, _ *agentcore.Agent, req subagent.ForkRequest, _ agentcore.StreamSink) (agentcore.RunResult, error) {
		calls++
		if calls == 1 {
			return agentcore.RunResult{Final: "not JSON", NativeState: json.RawMessage(opaque), NativeRevision: "test-revision", Messages: []agentcore.Message{{Role: agentcore.RoleAssistant, Content: "display-only"}}}, nil
		}
		if req.Previous == nil || string(req.Previous.NativeState) != opaque || req.Previous.NativeRevision != "test-revision" || !strings.Contains(req.Prompt, "failed output_schema validation") {
			t.Errorf("correction rebuilt or lost native state: %+v", req)
		}
		return agentcore.RunResult{Final: `{"fruit":"banana"}`, StopReason: "stop"}, nil
	}}
	host, err := forkParent(t, settings).OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	audit := executeSpawn(t, context.Background(), host, `{"task":"name a fruit","output_schema":`+fruitSchema+`}`)
	if calls != 2 || audit.Trace.Error != "" {
		t.Fatalf("correction failed: calls=%d audit=%+v", calls, audit)
	}
}

func TestSubagentChildRunsOnTheNativeEngine(t *testing.T) {
	agent, _ := subagentAgent(t, &subagent.Plugin{},
		AssistantToolCall("c1", subagent.ToolSpawnSubagent, `{"task":"echo banana and report"}`),
		AssistantToolCall("c2", "echo", `{"text":"banana"}`),
		nativeAnswer("the echo returned: banana"), nativeAnswer("child reported: banana"))
	res, err := agent.Prompt(context.Background(), "delegate")
	if err != nil || res.Final != "child reported: banana" {
		t.Fatalf("native child: %q %v", res.Final, err)
	}
}
