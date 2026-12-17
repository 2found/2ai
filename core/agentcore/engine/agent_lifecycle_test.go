package engine_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/2found/2ai/core/agentcore/engine"
	"github.com/2found/2ai/core/ai"
)

func completedAgentStream(context.Context, json.RawMessage, ai.TranscriptContext, map[string]any) (*ai.AssistantMessageEventStream, error) {
	stream := ai.NewAssistantMessageEventStream()
	stream.End(&ai.Message{Role: "assistant", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "done"}), StopReason: "stop"})
	return stream, nil
}

func newAgentForTest(t *testing.T, config engine.AgentConfig) *engine.Agent {
	t.Helper()
	if config.StreamFn == nil {
		config.StreamFn = completedAgentStream
	}
	agent, err := engine.NewAgent(engine.AgentOptions{AgentConfig: config})
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func TestAgentWaitsForEndSubscribers(t *testing.T) {
	agent := newAgentForTest(t, engine.AgentConfig{})
	entered, release := make(chan struct{}), make(chan struct{})
	var signal context.Context
	observations := []string{}
	agent.Subscribe(&engine.Listener{Handle: func(ctx context.Context, event engine.Event) error {
		if event.Type != "agent_end" {
			return nil
		}
		signal = ctx
		if !agent.State().IsStreaming {
			t.Error("agent became idle before end subscribers settled")
		}
		observations = append(observations, "first entered")
		close(entered)
		<-release
		observations = append(observations, "first settled")
		return nil
	}})
	agent.Subscribe(&engine.Listener{Handle: func(_ context.Context, event engine.Event) error {
		if event.Type == "agent_end" {
			observations = append(observations, "second")
		}
		return nil
	}})
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	done := make(chan error, 1)
	go func() { done <- agent.Prompt(parent, "go") }()
	<-entered
	select {
	case <-done:
		t.Error("Prompt returned while end subscriber was active")
	default:
	}
	if err := agent.Prompt(context.Background(), "busy"); err == nil {
		t.Error("concurrent prompt admitted")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(observations, []string{"first entered", "first settled", "second"}) {
		t.Fatalf("subscriber ordering: %v", observations)
	}
	if agent.State().IsStreaming || agent.State().StreamingMessage != nil {
		t.Fatal("agent did not settle")
	}
	cancelParent()
	if signal.Err() != nil {
		t.Fatal("successful run's saved signal was spuriously aborted")
	}
}

func TestAgentListenersUseLiveIdentitySet(t *testing.T) {
	agent := newAgentForTest(t, engine.AgentConfig{})
	order := []string{}
	third := &engine.Listener{Handle: func(_ context.Context, event engine.Event) error {
		if event.Type == "agent_start" {
			order = append(order, "third")
		}
		return nil
	}}
	second := &engine.Listener{Handle: func(_ context.Context, event engine.Event) error {
		if event.Type == "agent_start" {
			order = append(order, "second")
		}
		return nil
	}}
	var removeSecond func()
	first := &engine.Listener{Handle: func(_ context.Context, event engine.Event) error {
		if event.Type == "agent_start" {
			order = append(order, "first")
			removeSecond()
			agent.Subscribe(third)
		}
		return nil
	}}
	removeFirst := agent.Subscribe(first)
	agent.Subscribe(first) // Same listener identity is not a second subscription.
	removeSecond = agent.Subscribe(second)
	if err := agent.Prompt(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"first", "third"}) {
		t.Fatalf("live listener set: %v", order)
	}
	removeFirst()
	order = nil
	if err := agent.Prompt(context.Background(), "again"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"third"}) {
		t.Fatalf("unsubscribe: %v", order)
	}
}

func TestAgentCopiesInitialArraysAndSharesStateLists(t *testing.T) {
	messages := []*ai.Message{{Role: "user", Content: ai.TextContent("original")}}
	tools := []*engine.Tool{{Tool: ai.Tool{Name: "original", Parameters: json.RawMessage(`{}`)}}}
	agent, err := engine.NewAgent(engine.AgentOptions{InitialState: engine.InitialState{Messages: messages, Tools: tools}, AgentConfig: engine.AgentConfig{StreamFn: completedAgentStream}})
	if err != nil {
		t.Fatal(err)
	}
	messages[0] = &ai.Message{Role: "custom"}
	tools[0] = &engine.Tool{}
	if agent.State().Messages.Get(1).Role != "user" || agent.State().Tools.Get(0).Name != "original" {
		t.Fatal("constructor retained caller array")
	}
	state := agent.State()
	state.Messages.Set(0, &ai.Message{Role: "custom"})
	state.Tools.Set(0, &engine.Tool{Tool: ai.Tool{Name: "edited"}})
	if agent.State().Messages.Get(0).Role != "custom" || agent.State().Tools.Get(0).Name != "edited" {
		t.Fatal("state getter detached live collection")
	}
}

func TestAgentParentCancellation(t *testing.T) {
	entered := make(chan struct{})
	agent := newAgentForTest(t, engine.AgentConfig{StreamFn: func(ctx context.Context, _ json.RawMessage, _ ai.TranscriptContext, _ map[string]any) (*ai.AssistantMessageEventStream, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- agent.Prompt(ctx, "cancel") }()
	<-entered
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("parent cancellation did not reach stream")
	}
	state := agent.State()
	if state.Messages.Get(state.Messages.Len()-1).StopReason != "aborted" || state.IsStreaming {
		t.Fatal("parent cancellation did not settle aborted lifecycle")
	}
}
