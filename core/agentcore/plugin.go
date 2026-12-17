package agentcore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/2found/2ai/core/ai"
)

// agentcore composes an agent from plugins.
//
// Host capabilities — the tool registry, the
// permission gate, durability, compaction, spill, jobs, retrieval and guards —
// is contributed by a Plugin that registers into a
// Registry. Plugins configure capabilities around the engine; they do not
// replace its turn loop.
//
// This is deepseek-harness's "everything is a plugin" idea (it runs on Cordis)
// rebuilt for Go. What is deliberately NOT copied is the dependency-injection
// framework: no reflection, no service container, no lifecycle graph. A plugin
// here is a value with a Register method, a service is a typed field, and
// composition is a function call — so the whole mechanism is readable in one
// file and costs nothing at run time.
//
// The property worth the machinery is replaceability: a seam has exactly one
// provider and a plugin that registers it declares so. Swapping the model, the
// spill store, or the permission gate is a one-line change to a plugin list,
// not a fork of the loop.

// Plugin contributes capabilities to a Registry.
//
// A plugin must be idempotent with respect to its own configuration and must
// not depend on registration ORDER for correctness: services are keyed, and
// extension points are ordered by explicit Priority, not by when a plugin
// happened to run. Order-dependence is what makes plugin systems fragile, so
// the Registry refuses to provide it.
type Plugin interface {
	// Name identifies the plugin. Two plugins with the same name in one
	// composition is a configuration error, not a silent overwrite.
	Name() string
	// Register contributes services and extension points. Returning an error
	// aborts the whole composition — a plugin that cannot install its capability
	// must not leave a half-built agent behind.
	Register(r *Registry) error
}

// Priority orders listeners on an extension point. Lower runs first. The
// permission policy itself is not a hook: the executor consults it before every
// BeforeToolCall hook. PriorityGate is for hooks that also authorize (an
// injection guard), so they refuse a call before an ordinary hook observes it.
type Priority int

const (
	// PriorityGate is for authorizing hooks: they run before anything that could
	// observe or rewrite a call they would have blocked.
	PriorityGate Priority = -100
	// PriorityDefault is ordinary consumer behavior.
	PriorityDefault Priority = 0
	// PriorityLate is for observers that want to see the final decision.
	PriorityLate Priority = 100
)

// Registry is the composition surface. Plugins write to it; Build reads from it.
//
// It is not a general service locator: the seams are named fields, so a missing
// or duplicated provider is a compile-time-shaped error rather than a runtime
// lookup failure, and reading the registry needs no type assertions.
type Registry struct {
	// current is the plugin being registered, named in conflict errors.
	current string
	// names are the registered plugins, so a duplicate name is refused.
	names map[string]bool

	// --- capability seams: exactly one provider each -----------------------
	seams map[string]string // seam name -> plugin that claimed it

	nativeProvider *ai.FallbackProvider
	model          string
	tools          *ToolSet
	policy         Policy
	memory         MemoryStore

	// --- configuration contributed by plugins ------------------------------
	limits Limits
	// env configures the host's tool execution boundary. Its infrastructure
	// capabilities are not independently registered agent plugins.
	env               Env
	definition        AgentDefinition
	compaction        CompactionSettings
	compactionModel   *ai.FallbackProvider
	contextWindow     int
	retry             RetryPolicy
	goal              string
	maxTokens         int
	reasoningEffort   string
	outputSchema      *OutputSchema
	toolChoice        ToolChoice
	parallelToolCalls *bool
	cacheKey          string
	cacheRetention    string
	schemaTransform   func(ToolSchema) ToolSchema

	budgetGate  func(ctx context.Context, u Usage) bool
	getSteering func(ctx context.Context) []Message
	extensions  []ExtensionFactory
	// toolOwners names the plugin that added each tool, for collision errors.
	toolOwners map[string]string

	// --- extension points: many listeners, explicitly ordered --------------
	hooks []prioritizedHooks
}

// prioritizedHooks is one plugin's hook contribution with its ordering key.
type prioritizedHooks struct {
	priority Priority
	hooks    Hooks
}

// newRegistry builds an empty registry seeded with agentcore's defaults, so a
// plugin only has to override what it actually changes.
func newRegistry() *Registry {
	return &Registry{
		names:      map[string]bool{},
		seams:      map[string]string{},
		tools:      NewToolSet(),
		limits:     DefaultLimits(),
		env:        DefaultEnv(),
		compaction: DefaultCompactionSettings(),
		retry:      DefaultRetryPolicy(),
		policy:     DenyAll{},
		toolOwners: map[string]string{},
	}
}

// claim records that the current plugin is the sole provider of a seam,
// rejecting a second claim. Two plugins silently fighting over the model or
// the permission gate is precisely the failure a plugin system must not have.
func (r *Registry) claim(seam string) error {
	if owner, taken := r.seams[seam]; taken {
		return fmt.Errorf("agentcore: plugin %q cannot provide %s — plugin %q already does", r.current, seam, owner)
	}
	r.seams[seam] = r.current
	return nil
}

// --- seam setters --------------------------------------------------------
//
// This is the plugin API. Everything a plugin can contribute goes through one
// of these, which is what lets plugins live in their own packages
// (feature/plugins/...) without reaching into Registry's unexported fields —
// and what lets a plugin outside this repo be a first-class citizen.
//
// Each seam setter returns an error when the seam is already claimed, so a
// composition mistake surfaces at Build time naming both plugins.

// setSeam is the one implementation behind every seam setter: claim, assign.
func setSeam[T any](r *Registry, seam string, field *T, val T) error {
	if err := r.claim(seam); err != nil {
		return err
	}
	*field = val
	return nil
}

// --- spine ---

// SetModel names the primary model.
func (r *Registry) SetModel(model string) error {
	if err := r.claim("model"); err != nil {
		return err
	}
	r.model = model
	return nil
}

// SetContextWindow declares the primary model's input window in tokens, which
// caps the compaction budget. It is a separate seam from SetModel because the
// window is knowledge about the model rather than a way to reach it: the same
// provider serves models with different windows, and a composition that cannot
// find out leaves it at 0 rather than guessing.
func (r *Registry) SetContextWindow(tokens int) error {
	return setSeam(r, "context_window", &r.contextWindow, tokens)
}

// SetRetry overrides the same-model backoff policy applied before escalation.
// Zero fields are filled from DefaultRetryPolicy().
func (r *Registry) SetRetry(p RetryPolicy) error {
	return setSeam(r, "retry", &r.retry, p.Normalized())
}

// SetMaxTokens caps the model's output tokens per turn (0 = provider default).
func (r *Registry) SetMaxTokens(n int) error { return setSeam(r, "max_tokens", &r.maxTokens, n) }

// SetReasoningEffort asks reasoning models for that much thinking per turn.
func (r *Registry) SetReasoningEffort(e string) error {
	return setSeam(r, "reasoning_effort", &r.reasoningEffort, e)
}

// SetOutputSchema constrains every text answer to a JSON Schema at the provider.
func (r *Registry) SetOutputSchema(s *OutputSchema) error {
	return setSeam(r, "output_schema", &r.outputSchema, s)
}

// SetToolChoice configures provider-neutral tool routing for ordinary turns.
func (r *Registry) SetToolChoice(choice ToolChoice) error {
	if err := choice.Validate(); err != nil {
		return err
	}
	return setSeam(r, "tool_choice", &r.toolChoice, choice)
}

// SetParallelToolCalls configures the optional provider generation hint.
func (r *Registry) SetParallelToolCalls(enabled bool) error {
	value := enabled
	return setSeam(r, "parallel_tool_calls", &r.parallelToolCalls, &value)
}

// SetPromptCache opts every provider call into prompt caching under key.
func (r *Registry) SetPromptCache(key, retention string) error {
	if err := r.claim("prompt_cache"); err != nil {
		return err
	}
	r.cacheKey, r.cacheRetention = key, retention
	return nil
}

// --- identity ---

// SetDefinition installs the authored persona, skills, and instructions.
func (r *Registry) SetDefinition(d AgentDefinition) error {
	return setSeam(r, "definition", &r.definition, d)
}

// SetLimits overrides the run's bounds (turns, tool calls, context, result size).
func (r *Registry) SetLimits(l Limits) error { return setSeam(r, "limits", &r.limits, l) }

// SetEnv installs the host's tool execution environment as one value.
// Sandbox backends are bound to tools by the host; credential resolution runs
// inside the executor after permission checks, not as an agent extension.
func (r *Registry) SetEnv(e Env) error { return setSeam(r, "env", &r.env, e) }

// --- governance ---

// SetPolicy installs the permission policy. The executor consults it for every
// gated call before any BeforeToolCall hook, so no composition can install a
// policy and forget to enforce it. nil installs DenyAll.
func (r *Registry) SetPolicy(p Policy) error {
	if p == nil {
		p = DenyAll{}
	}
	return setSeam(r, "policy", &r.policy, p)
}

// SetGoal declares the condition under which the run may stop.
func (r *Registry) SetGoal(goal string) error { return setSeam(r, "goal", &r.goal, goal) }

// SetBudgetGate installs the per-turn spend ceiling.
func (r *Registry) SetBudgetGate(fn func(ctx context.Context, u Usage) bool) error {
	return setSeam(r, "budget_gate", &r.budgetGate, fn)
}

// SetMemory installs the working-memory store.
func (r *Registry) SetMemory(m MemoryStore) error { return setSeam(r, "memory", &r.memory, m) }

// SetCompaction installs the compaction settings of a native run.
func (r *Registry) SetCompaction(s CompactionSettings) error {
	s.ClearToolResults.ExcludeTools = slices.Clone(s.ClearToolResults.ExcludeTools)
	return setSeam(r, "compaction", &r.compaction, s)
}

// SetCompactionModel gives the standalone summary call its own, usually
// cheaper, models instead of the run's. The shared-cache summary still asks
// the run's model first, since only it holds the cache; set
// CompactionSettings.StandaloneSummary to send every summary here.
func (r *Registry) SetCompactionModel(p *ai.FallbackProvider) error {
	if p == nil || len(p.Candidates) == 0 {
		return fmt.Errorf("agentcore: plugin %q cannot install a compaction model without candidates", r.current)
	}
	return setSeam(r, "compaction_model", &r.compactionModel, p)
}

// --- steering and delegation ---

// SetSteeringSource installs the mid-run steering queue, drained at the top of
// every turn.
func (r *Registry) SetSteeringSource(fn func(ctx context.Context) []Message) error {
	return setSeam(r, "steering", &r.getSteering, fn)
}

// AddExtension contributes a run capability. Unlike a seam this is additive
// and unkeyed — several extensions may intercept the same point and they
// compose in registration order — because a capability is not a slot: two
// interceptors bounding a tool result is a waterfall, not a conflict.
//
// The registry never inspects what the factory does. It cannot: the loop
// discovers each extension's abilities by type assertion at run start, so the
// set of things a plugin may do is open, and adding a new kind of plugin does
// not touch this file.
func (r *Registry) AddExtension(f ExtensionFactory) {
	if f == nil {
		return
	}
	r.extensions = append(r.extensions, f)
}

// AddTools contributes tools to the run's registry. Unlike a seam this is
// additive: many plugins may each contribute capabilities. A tool name another
// registration already provides is an error naming both owners.
func (r *Registry) AddTools(tools ...Tool) error {
	next, err := r.tools.withNew(tools...)
	if err != nil {
		for _, t := range tools {
			if t == nil {
				continue
			}
			if owner, taken := r.toolOwners[t.Name()]; taken {
				return fmt.Errorf("agentcore: plugin %q cannot add tool %q — plugin %q already does", r.current, t.Name(), owner)
			}
		}
		return fmt.Errorf("agentcore: plugin %q: %w", r.current, err)
	}
	for _, t := range tools {
		if t != nil {
			r.toolOwners[t.Name()] = r.current
		}
	}
	r.tools = next
	return nil
}

// AddHooks contributes lifecycle listeners at the given priority. Listeners run
// in priority order, ties broken by registration order, so behavior never
// depends on how the plugin list happened to be sorted.
func (r *Registry) AddHooks(p Priority, h Hooks) {
	r.hooks = append(r.hooks, prioritizedHooks{priority: p, hooks: h})
}

// register runs one plugin, naming it in any conflict it causes.
func (r *Registry) register(p Plugin) error {
	name := p.Name()
	if name == "" {
		return errors.New("agentcore: a plugin must have a name")
	}
	if r.names[name] {
		return fmt.Errorf("agentcore: plugin %q is registered twice", name)
	}
	r.names[name] = true
	r.current = name
	defer func() { r.current = "" }()
	if err := p.Register(r); err != nil {
		return fmt.Errorf("agentcore: plugin %q: %w", name, err)
	}
	return nil
}

// mergedHooks flattens every contribution into one ordered Hooks value.
func (r *Registry) mergedHooks() Hooks {
	ordered := append([]prioritizedHooks{}, r.hooks...)
	// Stable: ties keep registration order.
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].priority < ordered[j].priority })
	var out Hooks
	for _, ph := range ordered {
		h := ph.hooks
		out.Before = append(out.Before, h.Before...)
		out.After = append(out.After, h.After...)
		out.BeforeAgentStart = append(out.BeforeAgentStart, h.BeforeAgentStart...)
		out.TurnStart = append(out.TurnStart, h.TurnStart...)
		out.TurnEnd = append(out.TurnEnd, h.TurnEnd...)
		out.BeforeCompact = append(out.BeforeCompact, h.BeforeCompact...)
		out.AgentEnd = append(out.AgentEnd, h.AgentEnd...)
		out.Context = append(out.Context, h.Context...)
		out.BeforeProviderRequest = append(out.BeforeProviderRequest, h.BeforeProviderRequest...)
		out.MessageEnd = append(out.MessageEnd, h.MessageEnd...)
		// The strictest policy any plugin asked for wins: a plugin that treats a
		// hook failure as fatal must not be silently downgraded by one that does
		// not care.
		if h.ErrorPolicy == HookThrow {
			out.ErrorPolicy = HookThrow
		}
		if h.OnError != nil {
			prev := out.OnError
			next := h.OnError
			if prev == nil {
				out.OnError = next
			} else {
				out.OnError = func(source string, err error) { prev(source, err); next(source, err) }
			}
		}
	}
	return out
}

// SetNativeProvider installs the native provider composition.
func (r *Registry) SetNativeProvider(p *ai.FallbackProvider) error {
	return setSeam(r, "native_provider", &r.nativeProvider, p)
}
