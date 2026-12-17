package preset_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/2found/2ai/compose/preset"
	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/feature/plugins/finishguard"
	"github.com/2found/2ai/feature/plugins/goal"
	"github.com/2found/2ai/feature/plugins/jobs"
	"github.com/2found/2ai/feature/plugins/repeatguard"
	"github.com/2found/2ai/feature/plugins/sessionquery"
	"github.com/2found/2ai/feature/plugins/spill"
	"github.com/2found/2ai/feature/plugins/subagent"
	"github.com/2found/2ai/feature/plugins/todo"
)

// echoTool is a minimal host tool for composition tests.
type echoTool struct{ name string }

func (t *echoTool) Name() string { return t.name }

func (t *echoTool) Schema() agentcore.ToolSchema {
	return agentcore.ToolSchema{Name: t.name, Description: "echo", Parameters: map[string]any{"type": "object"}}
}

func (t *echoTool) Run(ctx context.Context, args string) (string, error) { return args, nil }

func fixtureProvider() *ai.FallbackProvider {
	return &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"fixture"}`), Stream: ai.ScriptedStream()}}}
}

// baseConfig grants the host tool and delegation, so what an agent advertises
// shows which plugins reached it.
func baseConfig() agentcore.Config {
	return agentcore.Config{
		NativeProvider: fixtureProvider(),
		Model:          "fixture",
		Goal:           "ship it",
		Tools:          agentcore.NewToolSet(&echoTool{name: "echo"}),
		Policy:         agentcore.NewAllowList("echo", subagent.ToolSpawnSubagent, todo.ToolName),
	}
}

// advertised lists the tools a composed agent offers its model.
func advertised(t *testing.T, a *agentcore.Agent) map[string]bool {
	t.Helper()
	host, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	raw, err := host.Definitions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var definitions []struct{ Name string }
	if err := json.Unmarshal(raw, &definitions); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, d := range definitions {
		names[d.Name] = true
	}
	return names
}

func build(t *testing.T, plugins ...agentcore.Plugin) *agentcore.Agent {
	t.Helper()
	a, err := agentcore.Build(plugins...)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return a
}

// TestPluginsAgreesWithNew: both entry points route Config through the same
// applier, so they advertise the same tools.
func TestPluginsAgreesWithNew(t *testing.T) {
	cfg := baseConfig()
	fromConfig, err := agentcore.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want, got := advertised(t, fromConfig), advertised(t, build(t, preset.Plugins(cfg)...))
	if len(want) != len(got) || !got["echo"] {
		t.Fatalf("Plugins diverged from New: %v vs %v", got, want)
	}
}

// TestFullIsPluginsPlusTheEjectables is the containment contract: Full may only
// ADD to Plugins, and every plugin name stays unique.
func TestFullIsPluginsPlusTheEjectables(t *testing.T) {
	cfg := baseConfig()
	base := preset.Plugins(cfg)
	full := preset.Full(cfg, preset.Options{Spill: spill.NewMemorySpillStore(), Plan: todo.NewStore(), Subagents: &subagent.Plugin{}})
	for i, p := range base {
		if full[i].Name() != p.Name() {
			t.Fatalf("Full diverged from Plugins at %d: %q != %q", i, full[i].Name(), p.Name())
		}
	}
	names := map[string]bool{}
	for _, p := range full {
		if names[p.Name()] {
			t.Fatalf("duplicate plugin name %q in Full", p.Name())
		}
		names[p.Name()] = true
	}
	for _, want := range []string{"config", "goal", "memory", "spill", "jobs", "repeat_guard", "session_query", "todo", "subagent"} {
		if !names[want] {
			t.Fatalf("Full is missing the %q plugin", want)
		}
	}
	tools := advertised(t, build(t, full...))
	for _, want := range []string{"echo", "read_spill", jobs.ToolName, todo.ToolName, subagent.ToolSpawnSubagent} {
		if !tools[want] {
			t.Errorf("%s did not reach the composed agent: %v", want, tools)
		}
	}
}

// TestFullDegradesWithoutStorage: the zero Options must still build. Spilling
// needs a durable store, and the honest answer to "none supplied" is to leave
// the loop's own truncation in place.
func TestFullDegradesWithoutStorage(t *testing.T) {
	tools := advertised(t, build(t, preset.Full(baseConfig(), preset.Options{})...))
	if tools["read_spill"] {
		t.Fatal("spill installed with no store")
	}
	if !tools[jobs.ToolName] {
		t.Fatal("jobs needs no configuration and must still install")
	}
}

// TestJobToolsAreBookkeeping pins the interaction between two plugins that do
// not know about each other: polling a background job is administration, so the
// repeat guard must see the job_* tools as transparent rather than nudging the
// legitimate "check the same job until it finishes" chain as a stuck loop, and
// the turn spent polling must not be charged against MaxTurns.
func TestJobToolsAreBookkeeping(t *testing.T) {
	ext, err := jobs.Plugin{}.BeginRun(context.Background(), agentcore.RunInfo{Owner: "run_1"})
	if err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	provider, ok := ext.(interface{ Tools() []agentcore.Tool })
	if !ok {
		t.Fatal("the jobs extension no longer contributes tools")
	}
	tools := provider.Tools()
	if len(tools) == 0 {
		t.Fatal("the jobs extension contributed no tools")
	}
	for _, tool := range tools {
		bk, ok := tool.(agentcore.BookkeepingTool)
		if !ok || !bk.Bookkeeping() {
			t.Fatalf("%q is not declared bookkeeping", tool.Name())
		}
	}
}

// TestFullGatesAResumedRun checkpoints a failed native run and restores it
// through the deployment preset. The new host has no configured goal; only
// the opaque checkpoint can re-arm the completion gate.
func TestFullGatesAResumedRun(t *testing.T) {
	ctx := context.Background()
	retry := agentcore.RetryPolicy{MaxAttempts: 1}
	provider := func(stream ai.StreamFn) *ai.FallbackProvider {
		return &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"test"}`), Stream: stream}}}
	}
	cfg := agentcore.Config{
		NativeProvider: provider(func(context.Context, json.RawMessage, ai.TranscriptContext, map[string]any) (*ai.AssistantMessageEventStream, error) {
			return nil, errors.New("provider unavailable")
		}),
		Model: "test", Goal: "count the beans", Retry: &retry,
	}
	opts := preset.Options{Spill: spill.NewMemorySpillStore(), NativeHistory: true}
	first, err := agentcore.Build(preset.Full(cfg, opts)...)
	if err != nil {
		t.Fatal(err)
	}
	failed, err := first.Prompt(ctx, "count the beans")
	if err == nil || len(failed.NativeState) == 0 {
		t.Fatalf("expected checkpointed failure: %v", err)
	}

	calls := 0
	script := ai.ScriptedStream(
		ai.Message{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "42 beans"})},
		ai.Message{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "42 beans.\nSTATUS: DONE"})},
	)
	cfg.NativeProvider = provider(func(ctx context.Context, model json.RawMessage, view ai.TranscriptContext, options map[string]any) (*ai.AssistantMessageEventStream, error) {
		calls++
		if calls == 2 {
			raw, _ := json.Marshal(view.Messages())
			if !strings.Contains(string(raw), "[goal gate]") {
				t.Error("recovered goal did not add its continuation nudge")
			}
		}
		return script(ctx, model, view, options)
	})
	cfg.Goal = ""
	resumed, err := agentcore.Build(preset.Full(cfg, opts)...)
	if err != nil {
		t.Fatal(err)
	}
	res, err := resumed.RunNative(ctx, agentcore.NativeRun{State: failed.NativeState, Input: []agentcore.Message{{Role: agentcore.RoleUser, Content: "continue"}}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || !strings.Contains(res.Final, "STATUS: DONE") {
		t.Fatalf("recovered goal failed to gate: calls=%d final=%q", calls, res.Final)
	}
	var checkpoint struct{ Goal string }
	if err := json.Unmarshal(res.NativeState, &checkpoint); err != nil || checkpoint.Goal != "count the beans" {
		t.Fatalf("resumed checkpoint lost goal: %+v %v", checkpoint, err)
	}
}

// TestEjectRemovesEveryTrace: build the same agent with and without a
// capability, and the one without must not advertise its tool. This fails if
// someone re-couples the loop to a plugin by name.
func TestEjectRemovesEveryTrace(t *testing.T) {
	for _, tc := range []struct {
		plugin agentcore.Plugin
		tool   string
	}{
		{spill.To(spill.NewMemorySpillStore()), "read_spill"},
		{jobs.Plugin{}, jobs.ToolName},
		{subagent.Plugin{}, subagent.ToolSpawnSubagent},
	} {
		t.Run(tc.plugin.Name(), func(t *testing.T) {
			cfg := baseConfig()
			if !advertised(t, build(t, append(preset.Plugins(cfg), tc.plugin)...))[tc.tool] {
				t.Fatalf("%s did not register", tc.plugin.Name())
			}
			if advertised(t, build(t, preset.Plugins(cfg)...))[tc.tool] {
				t.Fatalf("%s is still advertised without %s", tc.tool, tc.plugin.Name())
			}
		})
	}
}

// TestReplaceSwapsOnePlugin is how a host changes one capability of Full.
func TestReplaceSwapsOnePlugin(t *testing.T) {
	full := preset.Full(baseConfig(), preset.Options{Plan: todo.NewStore()})
	replaced := preset.Replace(full, todo.Plugin{Store: todo.NewStore(), CheckCompletion: true})
	if len(replaced) != len(full) {
		t.Fatalf("Replace changed the plugin count: %d -> %d", len(full), len(replaced))
	}
	if _, err := agentcore.Build(replaced...); err != nil {
		t.Fatalf("a replaced plugin must compose: %v", err)
	}
	if got := preset.Replace(preset.Plugins(baseConfig()), jobs.Plugin{}); got[len(got)-1].Name() != "jobs" {
		t.Fatal("Replace must append a plugin that was absent")
	}
}

func TestWithoutDropsAPlugin(t *testing.T) {
	full := preset.Plugins(baseConfig())
	trimmed := preset.Without(full, "goal", "memory")
	if len(trimmed) != len(full)-2 {
		t.Fatalf("Without removed %d plugins, want 2", len(full)-len(trimmed))
	}
	for _, p := range trimmed {
		if p.Name() == "goal" || p.Name() == "memory" {
			t.Fatalf("%q survived removal", p.Name())
		}
	}
	// Dropping something already absent is not an error.
	if len(preset.Without(trimmed, "nonexistent")) != len(trimmed) {
		t.Fatal("Without must ignore names that are not present")
	}
}

// TestPolicyDefaultsToDenyAll: a composition that forgets governance must not
// end up ungoverned.
func TestPolicyDefaultsToDenyAll(t *testing.T) {
	cfg := baseConfig()
	cfg.Policy = nil
	if tools := advertised(t, build(t, preset.Plugins(cfg)...)); tools["echo"] {
		t.Fatal("an agent with no policy must deny by default")
	}
}

// TestDuplicatePluginIsRefused: two plugins with one name is a configuration
// error, not a silent overwrite.
func TestDuplicatePluginIsRefused(t *testing.T) {
	if _, err := agentcore.Build(append(preset.Plugins(baseConfig()), jobs.Plugin{}, jobs.Plugin{})...); err == nil || !strings.Contains(err.Error(), "registered twice") {
		t.Fatalf("duplicate plugin accepted: %v", err)
	}
}

// TestEveryPluginSharesOneInterface pins feature/plugins/README.md's claim:
// every capability is a value with the same two methods, and every ejectable
// one is also an ExtensionFactory the loop drives without knowing its name.
func TestEveryPluginSharesOneInterface(t *testing.T) {
	for _, p := range preset.Plugins(baseConfig()) {
		if p.Name() == "" {
			t.Fatalf("plugin %T has no name", p)
		}
	}
	extensions := []agentcore.Plugin{
		goal.Plugin{Goal: "x"},
		finishguard.Plugin{Guard: func(context.Context, finishguard.State) string { return "" }},
		repeatguard.Plugin{Thresholds: []int{3}},
		spill.To(spill.NewMemorySpillStore()),
		jobs.Plugin{},
		sessionquery.Plugin{Native: true},
		subagent.Plugin{},
		todo.With(todo.NewStore()),
	}
	for _, p := range extensions {
		f, ok := p.(agentcore.ExtensionFactory)
		if !ok {
			t.Fatalf("%q is registered as an extension but does not implement ExtensionFactory", p.Name())
		}
		// An extension that cannot serve a bare run declines; it never fails it.
		ext, err := f.BeginRun(context.Background(), agentcore.RunInfo{Owner: "run_1"})
		if err != nil {
			t.Fatalf("%q failed BeginRun on a minimal run: %v", p.Name(), err)
		}
		if ext != nil {
			if ext.Name() == "" {
				t.Fatalf("%q returned an unnamed extension", p.Name())
			}
			if c, ok := ext.(agentcore.RunCloser); ok {
				c.CloseRun()
			}
		}
	}
}

// TestSeamsAreNotExtensions guards the split the other way: a capability the
// loop always uses is a seam and must not also pose as an ejectable extension.
func TestSeamsAreNotExtensions(t *testing.T) {
	seams := []agentcore.Plugin{
		agentcore.PolicyPlugin{Policy: agentcore.NewAllowList("echo")},
		agentcore.CompactionPlugin{},
		agentcore.ToolsPlugin{},
		agentcore.ConfigPlugin(baseConfig()),
	}
	for _, p := range seams {
		if _, ok := p.(agentcore.ExtensionFactory); ok {
			t.Fatalf("%q is a seam plugin but also implements ExtensionFactory", p.Name())
		}
	}
}
