package agentcore_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
)

// lateTool is a tool the model may only see after the extension activates it.
type lateTool struct{ name string }

func (t lateTool) Name() string { return t.name }
func (t lateTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{Name: t.name, Description: "late", Parameters: map[string]any{"type": "object"}}
}
func (t lateTool) Run(context.Context, string) (string, error) { return "ran " + t.name, nil }

// deferrer defers "late" and "never" until its own unlock tool runs; "never"
// is unlocked too but denied by policy.
type deferrer struct{ unlocked atomic.Bool }

type unlockTool struct{ d *deferrer }

func (unlockTool) Name() string { return "unlock" }
func (unlockTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{Name: "unlock", Description: "unlock", Parameters: map[string]any{"type": "object"}}
}
func (t unlockTool) Run(context.Context, string) (string, error) {
	t.d.unlocked.Store(true)
	return "unlocked", nil
}

func (d *deferrer) Name() string { return "deferrer" }
func (d *deferrer) Register(r *agentcore.Registry) error {
	r.AddExtension(d)
	return nil
}
func (d *deferrer) BeginRun(context.Context, agentcore.RunInfo) (agentcore.Extension, error) {
	return d, nil
}
func (d *deferrer) Tools() []agentcore.Tool {
	return []agentcore.Tool{unlockTool{d}, lateTool{"late"}, lateTool{"never"}}
}
func (d *deferrer) ToolDeferred(name string) bool {
	return (name == "late" || name == "never") && !d.unlocked.Load()
}

// A deferred tool is registered but undeclared; once its extension lets go it
// is declared before the next turn (and only then), appended, never reordered,
// and a tool the policy denies stays undeclared.
func TestToolDeferrerDeclaresActivatedToolsBetweenTurns(t *testing.T) {
	var offered [][]string
	turn := 0
	stream := func(ctx context.Context, model json.RawMessage, view ai.TranscriptContext, opts map[string]any) (*ai.AssistantMessageEventStream, error) {
		var names []string
		for _, tool := range ai.GetCurrentTools(view.Messages()) {
			names = append(names, tool.Name)
		}
		offered = append(offered, names)
		msgs := []ai.Message{
			{Role: "assistant", StopReason: "toolUse", Content: ai.BlockContent(ai.ContentBlock{Type: "toolCall", ID: "c1", Name: "late", Arguments: json.RawMessage(`{}`)})},
			{Role: "assistant", StopReason: "toolUse", Content: ai.BlockContent(ai.ContentBlock{Type: "toolCall", ID: "c2", Name: "unlock", Arguments: json.RawMessage(`{}`)})},
			{Role: "assistant", StopReason: "toolUse", Content: ai.BlockContent(ai.ContentBlock{Type: "toolCall", ID: "c3", Name: "late", Arguments: json.RawMessage(`{}`)})},
			{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "done"})},
		}
		next := msgs[min(turn, len(msgs)-1)]
		turn++
		return ai.ScriptedStream(next)(ctx, model, view, opts)
	}
	retry := agentcore.RetryPolicy{MaxAttempts: 1}
	provider := &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"test","contextWindow":128000}`), Stream: stream}}}
	a, err := agentcore.Build(
		agentcore.ConfigPlugin(agentcore.Config{NativeProvider: provider, Model: "test", Retry: &retry, Policy: agentcore.NewAllowList("unlock", "late")}),
		&deferrer{},
	)
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Prompt(context.Background(), "go")
	if err != nil || res.Final != "done" {
		t.Fatalf("run: %q %v", res.Final, err)
	}
	want := [][]string{{"unlock"}, {"unlock"}, {"unlock", "late"}, {"unlock", "late"}}
	if len(offered) != 4 {
		t.Fatalf("turns = %d: %v", len(offered), offered)
	}
	for i := range want {
		if !slices.Equal(offered[i], want[i]) {
			t.Errorf("turn %d declared %v, want %v", i+1, offered[i], want[i])
		}
	}
	// Turn 1 called the still-deferred tool: the engine had no such tool, so the
	// call was refused as an unknown tool. Only the call after activation ran.
	var late []string
	for _, tr := range res.Tools {
		if tr.Tool == "late" && tr.Error == "" {
			late = append(late, tr.CallID)
		}
	}
	if !slices.Equal(late, []string{"c3"}) {
		t.Errorf("late tool ran for calls %v, want only c3", late)
	}
}
