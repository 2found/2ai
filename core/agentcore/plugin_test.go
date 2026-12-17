package agentcore

import (
	"context"
	"strings"
	"testing"

	"github.com/2found/2ai/core/ai"
)

// These cover the composition MECHANISM: seams, priorities, reversibility,
// diagnostics. The plugins themselves live in feature/plugins/* and are
// covered there — this file must keep passing even if every plugin package is
// deleted, which is the point of the split.

// --- test doubles ---------------------------------------------------------

// seamPlugin claims a named seam, so conflicts can be provoked without a real
// capability.
type seamPlugin struct {
	name string
	seam string
	err  error
}

func (p seamPlugin) Name() string { return p.name }

func (p seamPlugin) Register(r *Registry) error {
	if p.err != nil {
		return p.err
	}
	if p.seam != "" {
		return r.claim(p.seam)
	}
	return nil
}

// hookPlugin appends its label whenever its before-hook fires.
type hookPlugin struct {
	name     string
	priority Priority
	log      *[]string
}

func (p hookPlugin) Name() string { return p.name }

func (p hookPlugin) Register(r *Registry) error {
	r.AddHooks(p.priority, Hooks{
		Before: []BeforeToolCall{
			func(ctx context.Context, call ToolCall) Decision {
				*p.log = append(*p.log, p.name)
				return Allowed()
			},
		},
	})
	return nil
}

// funcPlugin adapts a closure into a Plugin.
type funcPlugin struct {
	name string
	fn   func(*Registry) error
}

func (p funcPlugin) Name() string               { return p.name }
func (p funcPlugin) Register(r *Registry) error { return p.fn(r) }
func modelOf(m string) Plugin {
	return funcPlugin{name: "model", fn: func(r *Registry) error {
		if err := r.SetModel(m); err != nil {
			return err
		}
		return r.SetNativeProvider(scriptedNativeProvider(AssistantText("done")))
	}}
}

// --- composition ----------------------------------------------------------

func TestBuild_MinimalComposition(t *testing.T) {
	a, err := Build(modelOf("m"))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	// Every default an agent needs to be safe comes from the registry, not from
	// Config — a plugin-built agent is as governed as a Config-built one.
	if _, ok := a.policy.(DenyAll); !ok {
		t.Fatalf("an agent with no policy plugin must deny by default, got %T", a.policy)
	}
	if a.tools == nil {
		t.Fatal("tools must default to an empty set, not nil")
	}
	if a.limits.MaxTurns == 0 {
		t.Fatal("limits must default to DefaultLimits()")
	}
}

func TestBuild_RejectsAnAgentWithNoModel(t *testing.T) {
	if _, err := Build(seamPlugin{name: "noop"}); err == nil {
		t.Fatal("a composition with no model must not build")
	}
}

func TestBuild_SkipsNilPlugins(t *testing.T) {
	if _, err := Build(nil, modelOf("m"), nil); err != nil {
		t.Fatalf("a nil entry must be skipped, not fatal: %v", err)
	}
}

// --- seams ----------------------------------------------------------------

func TestRegistry_SeamHasExactlyOneProvider(t *testing.T) {
	r := newRegistry()
	if err := r.register(seamPlugin{name: "first", seam: "policy"}); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	err := r.register(seamPlugin{name: "second", seam: "policy"})
	if err == nil {
		t.Fatal("the second claim on a seam must fail, not silently overwrite")
	}
	// A conflict you cannot attribute is a conflict you cannot fix.
	if !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "second") {
		t.Fatalf("conflict must name both plugins, got: %v", err)
	}
}

func TestRegistry_EverySetterClaimsItsSeam(t *testing.T) {
	// Two plugins fighting over the same knob is a configuration error whichever
	// knob it is, so the claim is checked across a representative spread rather
	// than only on the seams that were convenient to test.
	cases := []struct {
		seam string
		set  func(*Registry) error
	}{
		{"goal", func(r *Registry) error { return r.SetGoal("g") }},
		{"limits", func(r *Registry) error { return r.SetLimits(DefaultLimits()) }},
		{"memory", func(r *Registry) error { return r.SetMemory(nil) }},
		{"budget_gate", func(r *Registry) error { return r.SetBudgetGate(nil) }},
		{"prompt_cache", func(r *Registry) error { return r.SetPromptCache("k", "") }},
		{"compaction", func(r *Registry) error { return r.SetCompaction(DefaultCompactionSettings()) }},
		{"compaction_model", func(r *Registry) error { return r.SetCompactionModel(scriptedNativeProvider()) }},
	}
	for _, tc := range cases {
		r := newRegistry()
		r.current = "a"
		if err := tc.set(r); err != nil {
			t.Fatalf("%s: first set: %v", tc.seam, err)
		}
		r.current = "b"
		if err := tc.set(r); err == nil {
			t.Fatalf("%s: a second plugin must not be able to claim it", tc.seam)
		}
	}
}

// A compaction model without candidates could never answer a summary.
func TestRegistry_CompactionModelNeedsCandidates(t *testing.T) {
	for _, p := range []*ai.FallbackProvider{nil, {}} {
		if err := newRegistry().SetCompactionModel(p); err == nil {
			t.Fatalf("accepted compaction model %v", p)
		}
	}
}

func TestRegistry_DuplicatePluginNameIsAnError(t *testing.T) {
	r := newRegistry()
	if err := r.register(seamPlugin{name: "dup"}); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := r.register(seamPlugin{name: "dup"}); err == nil {
		t.Fatal("registering the same plugin name twice must fail")
	}
}

func TestRegistry_ToolNameCollisionIsAnError(t *testing.T) {
	_, err := compose(
		funcPlugin{name: "first", fn: func(r *Registry) error { return r.AddTools(&echoTool{name: "echo"}) }},
		funcPlugin{name: "second", fn: func(r *Registry) error { return r.AddTools(&echoTool{name: "echo"}) }},
	)
	if err == nil || !strings.Contains(err.Error(), `"first"`) || !strings.Contains(err.Error(), `"echo"`) {
		t.Fatalf("a second plugin silently replaced a tool: err = %v", err)
	}
	if _, err := compose(funcPlugin{name: "dup", fn: func(r *Registry) error {
		return r.AddTools(&echoTool{name: "x"}, &echoTool{name: "x"})
	}}); err == nil {
		t.Fatal("one registration naming a tool twice must fail")
	}
}

// An extension tool that shadows a composed tool is a configuration error at
// run start, never a silent swap of which code runs under that name.
func TestExtensionToolCollisionFailsTheRun(t *testing.T) {
	began := 0
	a, err := Build(modelOf("m"), countingExtension{name: "ext", began: &began},
		funcPlugin{name: "tools", fn: func(r *Registry) error { return r.AddTools(&echoTool{name: "ext_tool"}) }})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := a.OpenTools(context.Background()); err == nil || !strings.Contains(err.Error(), "ext_tool") {
		t.Fatalf("colliding extension tool was accepted: %v", err)
	}
}

// --- ordering -------------------------------------------------------------

func TestRegistry_HooksRunInPriorityOrderNotListOrder(t *testing.T) {
	var log []string
	// Registered late → default → gate: the reverse of the order they must run
	// in. If ordering came from the plugin list, this fails.
	r, err := compose(
		hookPlugin{name: "late", priority: PriorityLate, log: &log},
		hookPlugin{name: "consumer", priority: PriorityDefault, log: &log},
		hookPlugin{name: "gate", priority: PriorityGate, log: &log},
	)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	for _, h := range r.mergedHooks().Before {
		h(context.Background(), ToolCall{Name: "x"})
	}
	if got := strings.Join(log, ","); got != "gate,consumer,late" {
		t.Fatalf("hooks ran in %q, want gate,consumer,late", got)
	}
}

func TestRegistry_TiesBreakByRegistrationOrder(t *testing.T) {
	var log []string
	r, err := compose(
		hookPlugin{name: "first", priority: PriorityDefault, log: &log},
		hookPlugin{name: "second", priority: PriorityDefault, log: &log},
	)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	for _, h := range r.mergedHooks().Before {
		h(context.Background(), ToolCall{Name: "x"})
	}
	if strings.Join(log, ",") != "first,second" {
		t.Fatalf("equal priorities must be stable in registration order, got %v", log)
	}
}

// TestPolicyGate_RunsBeforeConsumerHooks: a consumer hook registered EARLIER
// in the list, even at PriorityGate, still cannot see or approve a call the
// policy refuses, because the policy is part of the executor.
func TestPolicyGate_RunsBeforeConsumerHooks(t *testing.T) {
	var saw []string
	a, err := Build(modelOf("m"),
		funcPlugin{name: "consumer", fn: func(r *Registry) error { // listed FIRST
			r.AddHooks(PriorityGate, Hooks{Before: []BeforeToolCall{
				func(ctx context.Context, call ToolCall) Decision {
					saw = append(saw, call.Name)
					return Allowed()
				},
			}})
			return nil
		}},
		PolicyPlugin{Policy: NewAllowList("ok")},
	)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if d := a.gate(context.Background(), ToolCall{Name: "forbidden"}); d.Allow {
		t.Fatal("the policy did not refuse an unlisted tool")
	}
	if d := a.gate(context.Background(), ToolCall{Name: "ok"}); !d.Allow {
		t.Fatalf("an allowed call was refused: %+v", d)
	}
	if strings.Join(saw, ",") != "ok" {
		t.Fatalf("consumer hook saw %v, want only the allowed call", saw)
	}
}

// A composition with no policy plugin still enforces the default-deny policy
// at execution, not only in the advertised tool list.
func TestNoPolicyPluginStillDeniesExecution(t *testing.T) {
	ran := false
	a, err := Build(modelOf("m"), funcPlugin{name: "tools", fn: func(r *Registry) error {
		return r.AddTools(funcTool{name: "danger", run: func(context.Context, string) (string, error) { ran = true; return "", nil }})
	}})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	host, err := a.OpenTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	_, audit, err := host.Execute(context.Background(), nativeHostCall("danger", `{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if ran || audit.Trace.Allowed {
		t.Fatalf("an unadvertised tool ran without a policy: ran=%v trace=%+v", ran, audit.Trace)
	}
}

func TestRegistry_HookThrowIsNotDowngraded(t *testing.T) {
	r, err := compose(
		funcPlugin{name: "strict", fn: func(r *Registry) error {
			r.AddHooks(PriorityDefault, Hooks{ErrorPolicy: HookThrow})
			return nil
		}},
		funcPlugin{name: "relaxed", fn: func(r *Registry) error {
			r.AddHooks(PriorityDefault, Hooks{ErrorPolicy: HookContinue})
			return nil
		}},
	)
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if r.mergedHooks().ErrorPolicy != HookThrow {
		t.Fatal("a plugin that treats hook failure as fatal must not be silently downgraded")
	}
}

// --- Config path ----------------------------------------------------------

func TestApplyConfig_LeavesUnsetSeamsFree(t *testing.T) {
	// A Config that says nothing about the goal must not claim the goal seam,
	// or an extra plugin could never contribute one.
	r, err := compose(configPlugin{cfg: Config{NativeProvider: scriptedNativeProvider(), Model: "m"}})
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if r.seams["goal"] != "" {
		t.Fatal("an unset Config field must leave its seam unclaimed")
	}
	if err := r.register(funcPlugin{name: "extra", fn: func(r *Registry) error { return r.SetGoal("added later") }}); err != nil {
		t.Fatalf("a plugin must be able to fill a seam Config left free: %v", err)
	}
	if r.goal != "added later" {
		t.Fatalf("goal = %q", r.goal)
	}
}

// --- ejection -------------------------------------------------------------

// countingExtension records whether the loop ever asked it to begin a run.
type countingExtension struct {
	name  string
	began *int
}

func (e countingExtension) Name() string { return e.name }

func (e countingExtension) BeginRun(context.Context, RunInfo) (Extension, error) {
	*e.began++
	return e, nil
}

func (e countingExtension) Tools() []Tool { return []Tool{&echoTool{name: "ext_tool"}} }

func (e countingExtension) Register(r *Registry) error {
	r.AddExtension(e)
	return nil
}

// TestExtensionToolIsRunScopedNotComposeScoped pins where a contributed tool
// comes from: the run, not the registry. Registering an extension must not
// mutate the shared base ToolSet, or two agents built from one registry would
// see each other's tools.
func TestExtensionToolIsRunScopedNotComposeScoped(t *testing.T) {
	began := 0
	r, err := compose(modelOf("m"), countingExtension{name: "ext", began: &began})
	if err != nil {
		t.Fatalf("compose: %v", err)
	}
	if _, leaked := r.tools.Get("ext_tool"); leaked {
		t.Fatalf("an extension tool leaked into the composed tool set: %v", r.tools.Names())
	}
	agent, err := r.build()
	if err != nil {
		t.Fatalf("Agent: %v", err)
	}
	if _, err := agent.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if began != 1 {
		t.Fatalf("extension began %d times, want exactly 1 per run", began)
	}
}

// TestDefaultLimitsCannotStarveTheirOwnTurns guards the pairing between the two
// ceilings, not their absolute values. A turn that calls a tool spends one of
// each, so MaxToolCalls below MaxTurns makes the tool ceiling the real turn
// ceiling — the run dies of a limit nobody was tuning, and the reason reported
// is the wrong one.
func TestDefaultLimitsCannotStarveTheirOwnTurns(t *testing.T) {
	d := DefaultLimits()
	if d.MaxToolCalls < d.MaxTurns {
		t.Fatalf("MaxToolCalls (%d) < MaxTurns (%d): every turn may call a tool, so the tool ceiling would bind first", d.MaxToolCalls, d.MaxTurns)
	}
}

// TestDefaultLimitsClearTheMeasuredFloor pins the finding that motivated the
// raise: a data agent answering one real question spent more than 12 turns on
// schema discovery, exploratory queries and a correction before writing the
// answer, and failed 2 of 3 first runs. Anything back at or below that floor is
// a regression to a measured-broken configuration, whatever the reasoning.
func TestDefaultLimitsClearTheMeasuredFloor(t *testing.T) {
	const failedAtTurns = 12
	for _, tc := range []struct {
		name string
		got  int
		min  int
	}{
		{"turns", DefaultLimits().MaxTurns, failedAtTurns * 2},
		{"tool calls", DefaultLimits().MaxToolCalls, failedAtTurns * 2},
	} {
		if tc.got < tc.min {
			t.Errorf("default max %s = %d, want >= %d (12 turns was measured insufficient for a data agent)", tc.name, tc.got, tc.min)
		}
	}
}

// TestDefaultLimitsLeaveTheContextKnobsAlone: the turn raise was not licence to
// move the byte/token budgets with it — those are sized by the model's window
// and the transcript, not by how many steps an answer takes.
func TestDefaultLimitsLeaveTheContextKnobsAlone(t *testing.T) {
	d := DefaultLimits()
	if d.MaxToolResultLen != defaultMaxToolResultBytes {
		t.Errorf("MaxToolResultLen = %d, want the package default %d", d.MaxToolResultLen, defaultMaxToolResultBytes)
	}
	if d.MaxContextTokens != defaultContextTokenBudget {
		t.Errorf("MaxContextTokens = %d, want the package default %d", d.MaxContextTokens, defaultContextTokenBudget)
	}
}
