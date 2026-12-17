package agentcore

import "context"

// Forking is core because it is the ONE thing a delegation plugin cannot build
// from the outside: an Agent's capability-bearing fields are unexported, and
// they must stay that way — a child assembled field-by-field from a package
// that cannot see them would inherit whatever the author remembered, which is
// exactly how a child ends up with more scope than its parent.
//
// So the core answers "give me a child of yourself", and a plugin decides
// whether, when, and to whom to delegate. Core owns the inheritance rule;
// the plugin owns the policy.

// Fork builds an ephemeral child Agent for one delegated task.
//
// The child inherits every capability-bearing field verbatim — native provider,
// tools, policy, hooks, memory, definition, limits, env, compaction,
// retry, caching, output cap, and the parent's extensions — so scope can only
// NARROW, never widen. Each narrow policy is intersected with the parent's:
// the child may call a tool only when the parent's policy and every narrowing
// policy allow it. Independently of Fork, every run started from inside a tool
// call (a fork or a named delegate) is also held to the calling run's policy,
// which rides the context.
//
// It deliberately drops the run-control seams: no steering queue and no
// budget gate. A child is one bounded task, not a conversation.
//
// Depth is not a field: it rides the context (see WithDelegationDepth), so a
// cap holds across an A -> B -> A cycle the same as a straight chain.
func (a *Agent) Fork(narrow ...Policy) *Agent {
	child := &Agent{
		nativeProvider:    a.nativeProvider,
		model:             a.model,
		contextWindow:     a.contextWindow,
		tools:             a.tools,
		policy:            narrowPolicy(a.policy, narrow),
		hooks:             a.hooks,
		memory:            a.memory,
		def:               a.def,
		limits:            a.limits,
		env:               a.env,
		compaction:        a.compaction,
		compactionModel:   a.compactionModel,
		retry:             a.retry,
		cacheKey:          a.cacheKey,
		cacheRetention:    a.cacheRetention,
		maxTokens:         a.maxTokens,
		reasoningEffort:   a.reasoningEffort,
		outputSchema:      a.outputSchema,
		outputValidator:   a.outputValidator,
		toolChoice:        a.toolChoice,
		parallelToolCalls: cloneBool(a.parallelToolCalls),
		extensions:        a.extensions,
	}
	return child
}

// AddChildUsage folds a delegated run's usage into this agent's accumulator, so
// the parent's RunResult and its budget gate both account for what its children
// spent. A delegation plugin calls this for every child it drives — including
// one that FAILED, whose tokens were still burned.
func (a *Agent) AddChildUsage(u Usage) { a.addChildUsage(u) }

// Delegation depth is core, not a plugin concern, even though nothing in the
// core loop spawns anything.
//
// The reason is the cap: a delegation plugin bounds recursion by refusing to
// advertise its spawn tool past a maximum depth, and that only works if the
// depth an A -> B -> A cycle has reached survives crossing an agent boundary
// where the two agents may be composed with DIFFERENT plugins. So the counter
// rides the context, the loop reads it into RunInfo.Depth, and every extension
// sees the same number.

// delegationDepthKey carries how many delegation hops deep the current run is.
// Depth travels on ctx — not on the Agent — because a cross-agent delegate is a
// freshly built Agent whose struct fields know nothing of the caller; ctx is
// the only thread that survives the hop, so it is what stops A→B→A recursion.
type delegationDepthKey struct{}

// DelegationDepth returns the current delegation depth (0 for a top-level run).
func DelegationDepth(ctx context.Context) int {
	if v, ok := ctx.Value(delegationDepthKey{}).(int); ok {
		return v
	}
	return 0
}

// WithDelegationDepth returns ctx marked as depth hops deep. Consumers normally
// never call this — the spawn tool wraps the child ctx itself — but a consumer
// embedding a run inside another delegation system may seed a floor.
func WithDelegationDepth(ctx context.Context, depth int) context.Context {
	return context.WithValue(ctx, delegationDepthKey{}, depth)
}
