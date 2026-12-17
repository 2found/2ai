package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type nativeHostTool struct {
	name string
	run  func(context.Context, string) (string, error)
}

func (t nativeHostTool) Name() string { return t.name }
func (t nativeHostTool) Schema() ToolSchema {
	return ToolSchema{Name: t.name, Parameters: map[string]any{"type": "object"}}
}
func (t nativeHostTool) Run(ctx context.Context, args string) (string, error) {
	return t.run(ctx, args)
}

func nativeHostAgent(t *testing.T, cfg Config) *Agent {
	t.Helper()
	cfg.NativeProvider, cfg.Model = scriptedNativeProvider(AssistantText("unused")), "test"
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func nativeHostCall(name, args string) json.RawMessage {
	v, _ := json.Marshal(map[string]any{"toolCallId": "call", "toolName": name, "args": json.RawMessage(args)})
	return v
}

func TestToolHostPreservesGovernedExecutionBoundary(t *testing.T) {
	ctx := WithToolInvocationScope(context.Background(), "recorded-effect-1")
	var toolArgs, hookArgs, identity string
	var writes int
	read := nativeHostTool{"read", func(ctx context.Context, args string) (string, error) {
		toolArgs = args
		identity, _ = ToolInvocationScope(ctx)
		return strings.Repeat("result", 100), nil
	}}
	write := nativeHostTool{"write", func(context.Context, string) (string, error) { writes++; return "written", nil }}
	limits := DefaultLimits()
	limits.MaxToolResultLen = 80
	a := nativeHostAgent(t, Config{Tools: NewToolSet(read, write), Policy: NewAllowList("read"), Limits: &limits,
		Env: &Env{Credentials: stubResolver{resolve: func(args string) (string, error) {
			return strings.ReplaceAll(args, "{{cred:KEY}}", "resolved-secret"), nil
		}}, CredentialGrants: []CredentialGrant{{Name: "KEY", Tools: []string{"read"}}}},
		Hooks: Hooks{Before: []BeforeToolCall{func(_ context.Context, c ToolCall) Decision { hookArgs = c.Arguments; return Allowed() }}},
	})
	h, err := a.OpenTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	definitions, err := h.Definitions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(definitions), `"name":"write"`) || !strings.Contains(string(definitions), `"executionMode":"sequential"`) {
		t.Fatalf("incorrect native declarations: %s", definitions)
	}
	_, denied, err := h.Execute(ctx, nativeHostCall("write", `{}`), nil)
	if err != nil || denied.Trace.Allowed || writes != 0 || hookArgs != "" {
		t.Fatalf("gate bypassed: %+v %v", denied, err)
	}
	value, audit, err := h.Execute(ctx, nativeHostCall("read", `{"token":"{{cred:KEY}}"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolArgs, "resolved-secret") || strings.Contains(hookArgs, "resolved-secret") || strings.Contains(audit.Trace.Args, "resolved-secret") || strings.Contains(string(value), "resolved-secret") {
		t.Fatal("credential boundary not preserved")
	}
	if identity != "recorded-effect-1" || !audit.Executed {
		t.Fatalf("the tool lost the host's invocation scope: %q %+v", identity, audit)
	}
	var result struct {
		Content []struct{ Text string }
		IsError bool
	}
	if err := json.Unmarshal(value, &result); err != nil || result.IsError || len(result.Content) != 1 || len(result.Content[0].Text) > 80 {
		t.Fatalf("native result escaped output bound: %s %v", value, err)
	}
}

func TestToolHostNestedCallsSharePolicyAndBudget(t *testing.T) {
	var reads, writes int
	read := nativeHostTool{"read", func(context.Context, string) (string, error) { reads++; return "read", nil }}
	write := nativeHostTool{"write", func(context.Context, string) (string, error) { writes++; return "written", nil }}
	outer := nativeHostTool{"outer", func(ctx context.Context, _ string) (string, error) {
		invoke, ok := ToolInvokerFrom(ctx)
		if !ok {
			return "", errors.New("missing nested boundary")
		}
		if _, err := invoke.InvokeTool(ctx, "write", `{}`); err == nil {
			return "", errors.New("nested write allowed")
		}
		if _, err := invoke.InvokeTool(ctx, "read", `{}`); err != nil {
			return "", err
		}
		if _, err := invoke.InvokeTool(ctx, "read", `{}`); err == nil {
			return "", errors.New("nested call exceeded budget")
		}
		return "governed", nil
	}}
	limits := DefaultLimits()
	limits.MaxToolCalls = 2
	a := nativeHostAgent(t, Config{Tools: NewToolSet(outer, read, write), Policy: NewAllowList("outer", "read"), Limits: &limits})
	h, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	value, audit, err := h.Execute(context.Background(), nativeHostCall("outer", `{}`), nil)
	if err != nil || audit.Trace.Error != "" || reads != 1 || writes != 0 || !strings.Contains(string(value), "governed") {
		t.Fatalf("nested governance failed: %s %+v %v", value, audit, err)
	}
	_, audit, err = h.Execute(context.Background(), nativeHostCall("read", `{}`), nil)
	if err != nil || audit.Executed || audit.Trace.Reason != "tool-call budget exhausted" || reads != 1 {
		t.Fatalf("direct call got a separate budget: %+v %v", audit, err)
	}
}

type nativeHostExtension struct {
	closed   *atomic.Int32
	contexts *atomic.Int32
	failure  bool
}

type nativeHostRunContextKey struct{}

func (e nativeHostExtension) RunContext(ctx context.Context) context.Context {
	if e.contexts != nil {
		e.contexts.Add(1)
	}
	return context.WithValue(ctx, nativeHostRunContextKey{}, ctx)
}

func (e nativeHostExtension) Name() string {
	if e.failure {
		return "failure"
	}
	return "resource"
}
func (e nativeHostExtension) BeginRun(context.Context, RunInfo) (Extension, error) {
	if e.failure {
		return nil, errors.New("extension setup failed")
	}
	return e, nil
}
func (e nativeHostExtension) CloseRun() { e.closed.Add(1) }

func TestToolHostCloseCancelsCallsAndReleasesAgent(t *testing.T) {
	started := make(chan struct{})
	var closed atomic.Int32
	tool := nativeHostTool{"wait", func(ctx context.Context, _ string) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}}
	a := nativeHostAgent(t, Config{Tools: NewToolSet(tool), Policy: NewAllowList("wait"), Extensions: []ExtensionFactory{nativeHostExtension{closed: &closed}}})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	h, err := a.OpenTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if _, err := a.Prompt(ctx, "overlap"); !errors.Is(err, ErrBusy) {
		t.Fatalf("Agent busy slot bypassed: %v", err)
	}
	done := make(chan error, 1)
	go func() { _, _, err := h.Execute(ctx, nativeHostCall("wait", `{}`), nil); done <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("tool cancellation: %v", err)
	}
	if closed.Load() != 1 {
		t.Fatalf("extension close count: %d", closed.Load())
	}
	next, err := a.OpenTools(ctx)
	if err != nil {
		t.Fatalf("Agent busy slot leaked: %v", err)
	}
	_ = next.Close()
}

func TestToolHostSetupFailureClosesResources(t *testing.T) {
	var closed atomic.Int32
	a := nativeHostAgent(t, Config{Extensions: []ExtensionFactory{nativeHostExtension{closed: &closed}, nativeHostExtension{failure: true}}})
	for attempt := 1; attempt <= 2; attempt++ {
		_, err := a.OpenTools(context.Background())
		if err == nil || errors.Is(err, ErrBusy) || closed.Load() != int32(attempt) {
			t.Fatalf("setup leaked resources/busy slot: attempt=%d closed=%d err=%v", attempt, closed.Load(), err)
		}
	}
}

func TestToolHostContextContributionsOutliveIndividualCalls(t *testing.T) {
	var closed, contexts atomic.Int32
	var runContext context.Context
	type callbackKey struct{}
	tool := nativeHostTool{"context", func(ctx context.Context, _ string) (string, error) {
		runContext, _ = ctx.Value(nativeHostRunContextKey{}).(context.Context)
		if runContext == nil || ctx.Value(callbackKey{}) != "fenced-callback" {
			return "", errors.New("lost run or callback context")
		}
		return "ok", nil
	}}
	a := nativeHostAgent(t, Config{Tools: NewToolSet(tool), Policy: NewAllowList("context"), Extensions: []ExtensionFactory{nativeHostExtension{closed: &closed, contexts: &contexts}}})
	h, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for i := 0; i < 2; i++ {
		_, audit, err := h.Execute(context.WithValue(context.Background(), callbackKey{}, "fenced-callback"), nativeHostCall("context", `{}`), nil)
		if err != nil || audit.Trace.Error != "" {
			t.Fatalf("context contribution: %+v %v", audit, err)
		}
		if runContext.Err() != nil {
			t.Fatal("background work inherited a completed callback's cancellation")
		}
	}
	if contexts.Load() != 1 {
		t.Fatalf("RunContext called %d times", contexts.Load())
	}
	_ = h.Close()
	if runContext.Err() == nil || closed.Load() != 1 {
		t.Fatal("run context or extension outlived Close")
	}
}

func TestSchemaTransformRewritesOnlyTheDeclaration(t *testing.T) {
	read := nativeHostTool{"read", func(context.Context, string) (string, error) { return "ok", nil }}
	a := nativeHostAgent(t, Config{Tools: NewToolSet(read), Policy: NewAllowList("read")})
	a.schemaTransform = func(s ToolSchema) ToolSchema {
		s.Description, s.Parameters = "stub", map[string]any{"type": "object"}
		return s
	}
	h, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	definitions, err := h.Definitions(context.Background())
	if err != nil || !strings.Contains(string(definitions), `"description":"stub"`) {
		t.Fatalf("declaration not rewritten: %s %v", definitions, err)
	}
	if got, _ := h.tools.Get("read"); got.Schema().Description == "stub" {
		t.Fatal("the tool's own schema must not change")
	}
}

type nativeExternalHostTool struct{ nativeHostTool }

func (nativeExternalHostTool) ExternalContent() bool { return true }

type nativeRichHostTool struct {
	nativeHostTool
	rich func(context.Context, string) (ToolOutput, error)
}

func (t nativeRichHostTool) RunRich(ctx context.Context, args string) (ToolOutput, error) {
	return t.rich(ctx, args)
}

// A tool called from code gets the data: not cut to the model's result
// bound and not framed, with External telling the code it is untrusted.
// The code's own result, marked External, is framed for the model; the
// context the tool runs with is not nested, so a run it starts makes
// direct calls.
func TestToolHostNestedResultIsRawDataMarkedExternal(t *testing.T) {
	big := `{"rows":[` + strings.Repeat(`{"a":1},`, 2000) + `{"a":1}]}`
	api := nativeExternalHostTool{nativeHostTool{"api", func(ctx context.Context, _ string) (string, error) {
		if NestedToolCall(ctx) {
			return "", errors.New("the tool's own context reads as nested: a run it starts would not make direct calls")
		}
		return big, nil
	}}}
	var got ToolOutput
	var outerNested bool
	script := nativeRichHostTool{nativeHostTool: nativeHostTool{"script", nil}, rich: func(ctx context.Context, _ string) (ToolOutput, error) {
		outerNested = NestedToolCall(ctx)
		invoke, _ := ToolInvokerFrom(ctx)
		out, err := invoke.InvokeTool(ctx, "api", `{}`)
		got = out
		return ToolOutput{Content: "rows read", External: out.External}, err
	}}
	limits := DefaultLimits()
	limits.MaxToolResultLen = 1 << 10
	a := nativeHostAgent(t, Config{Tools: NewToolSet(script, api), Policy: NewAllowList("script", "api"), Limits: &limits})
	h, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	value, audit, err := h.Execute(context.Background(), nativeHostCall("script", `{}`), nil)
	if err != nil || audit.Trace.Error != "" {
		t.Fatalf("script: %s %+v %v", value, audit, err)
	}
	if got.Content != big || !got.External {
		t.Fatalf("nested result: %d bytes, external %v, framed %v", len(got.Content), got.External, strings.Contains(got.Content, "<external_content"))
	}
	if outerNested {
		t.Fatal("a direct call's context reads as nested")
	}
	if !strings.Contains(string(value), "external_content") || !strings.Contains(string(value), "rows read") {
		t.Fatalf("the script's result showing external data is not framed: %s", value)
	}
}
