package agentcore

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/2found/2ai/core/ai"
)

// Agent is a configured runtime instance: a native provider + model, an injected
// ToolSet, a Policy, lifecycle Hooks, an optional MemoryStore, and an
// AgentDefinition. It is product-agnostic — the same Agent type powers the
// Growth Analyst and any future consumer.
type Agent struct {
	// extensions are the per-run capability providers installed by plugins. The
	// loop dispatches to them through the interfaces in extension.go and never
	// names one, so removing a plugin removes its behavior with no core edit.
	extensions     []ExtensionFactory
	nativeProvider *ai.FallbackProvider
	model          string
	tools          *ToolSet
	policy         Policy
	hooks          Hooks
	memory         MemoryStore // optional; nil disables recall/persistence
	def            AgentDefinition
	limits         Limits
	env            Env
	// compaction tunes how a native run keeps its request inside
	// limits.MaxContextTokens.
	compaction CompactionSettings
	// compactionModel, when set, answers the standalone summary call instead
	// of the run's own models.
	compactionModel *ai.FallbackProvider
	// contextWindow is the primary model's input window in tokens (0 = unknown).
	contextWindow int
	// getSteering, when set, is drained at the top of every turn: any messages it
	// returns are threaded into the conversation before the model reasons, so a
	// user can inject a mid-run correction honored on the next turn (pi's steering
	// queue). The consumer owns the source (channel, DB, SSE input).
	getSteering func(ctx context.Context) []Message
	// goal, when non-empty, activates the run-level goal gate (session.go): the
	// completion contract is added to the system prompt and a normal finish
	// without a STATUS: DONE / STATUS: BLOCKED sentinel re-opens the run.
	goal string
	// budgetGate, when set, is consulted at the top of each turn with the run's
	// accumulated usage. Returning true triggers a graceful stop (#4): the loop
	// injects a final "budget exhausted — summarize and stop" user turn, strips
	// tools so the model can only write a wrap-up, and returns with StopReason
	// "budget_exhausted". The consumer owns the ceiling + spend lookup; agentcore
	// only sees the boolean verdict against the running Usage.
	budgetGate func(ctx context.Context, u Usage) bool
	// running is the single-flight guard (pi's phase machine, reduced to a binary
	// busy/idle for our run-only surface): a run sets it via CAS and clears it on
	// exit, so a second concurrent Prompt on the same Agent fails fast with ErrBusy
	// instead of racing on the shared run state. A hook may still drive a *different*
	// Agent instance reentrantly; only the same instance is single-flighted.
	running int32
	// retry bounds the same-model backoff retry of a transient provider failure
	// (429/5xx/network blip) before the loop escalates down the ladder, so a brief
	// outage no longer jumps straight to a pricier rung or aborts the run.
	retry RetryPolicy
	// cacheKey + cacheRetention, when cacheKey is non-empty, opt every provider call
	// in the run into prompt caching (OpenAI prompt_cache_key; Anthropic cache_control
	// on the system prefix). Empty (the default) leaves caching off, so providers and
	// compat servers that don't support it are unaffected.
	cacheKey       string
	cacheRetention string
	// schemaTransform, when set, rewrites each schema as it is declared to the
	// model (see Registry.SetSchemaTransform).
	schemaTransform func(ToolSchema) ToolSchema
	// maxTokens caps the model's output tokens per turn. 0 — the default — lets
	// the provider apply its own default (the gateway's cap), which can truncate
	// large outputs with stop_reason:"length". Set a generous value for agents
	// that emit big artifacts (long documents, full HTML pages).
	maxTokens int
	// reasoningEffort, when set, is passed through to providers that support a
	// reasoning/thinking-effort knob ("low" | "medium" | "high"; OpenAI-wire
	// reasoning_effort). Providers without the knob ignore it. Empty — the
	// default — sends nothing, so strict compat servers are unaffected.
	reasoningEffort string
	// outputSchema, when set, constrains every text answer to a JSON Schema at
	// the provider (structured outputs). outputValidator is compiled at build
	// time and enforces the same contract locally when a provider ignores it.
	// Verdict-shaped agents only.
	outputSchema      *OutputSchema
	outputValidator   outputValidator
	toolChoice        ToolChoice
	parallelToolCalls *bool
	// childUsage accumulates the usage of sub-agent runs spawned during the
	// current run (written by spawn_subagent, possibly from parallel tool
	// goroutines); runLoop folds and resets it into the RunResult so a parent
	// run's accounting includes what its children spent.
	childMu    sync.Mutex
	childUsage Usage
}

// addChildUsage folds one child run's usage into the parent's accumulator.
func (a *Agent) addChildUsage(u Usage) {
	a.childMu.Lock()
	a.childUsage = a.childUsage.Add(u)
	a.childMu.Unlock()
}

// takeChildUsage returns and resets the accumulated child usage.
func (a *Agent) takeChildUsage() Usage {
	a.childMu.Lock()
	u := a.childUsage
	a.childUsage = Usage{}
	a.childMu.Unlock()
	return u
}

// peekChildUsage returns the accumulated child usage WITHOUT resetting it, so the
// mid-run budget gate can meter sub-agent spend the loop has not yet folded into
// the run's RunResult (takeChildUsage does that once, on run exit).
func (a *Agent) peekChildUsage() Usage {
	a.childMu.Lock()
	u := a.childUsage
	a.childMu.Unlock()
	return u
}

// ErrBusy is returned by a run entry point (Prompt/Continue/…) when the Agent is
// already running. One Agent instance drives one run at a time; spin up a second
// instance (or wait for the first to finish) for concurrent work.
var ErrBusy = errors.New("agentcore: agent is busy with another run")

// tryAcquire claims the single-flight slot, reporting whether it was free.
func (a *Agent) tryAcquire() bool { return atomic.CompareAndSwapInt32(&a.running, 0, 1) }

// release frees the single-flight slot for the next run.
func (a *Agent) release() { atomic.StoreInt32(&a.running, 0) }

// Config wires an Agent. NativeProvider and Model are required; the
// rest have safe defaults (DenyAll policy, no memory, DefaultLimits, DefaultEnv).
type Config struct {
	// NativeProvider executes through engine with AI-owned fallback.
	NativeProvider *ai.FallbackProvider
	Model          string
	// ContextWindow is the primary model's input window in tokens. 0 means
	// unknown.
	ContextWindow int
	Tools         *ToolSet
	Policy        Policy
	Hooks         Hooks
	Memory        MemoryStore
	Definition    AgentDefinition
	Limits        *Limits
	Env           *Env
	// Compaction overrides the default compaction settings. nil uses
	// DefaultCompactionSettings().
	Compaction *CompactionSettings
	// CompactionProvider, when set, answers the standalone summary call
	// instead of the run's own models: usually a cheaper tier. The consumer's
	// tier system maps a "compaction" task kind onto it.
	CompactionProvider *ai.FallbackProvider
	// GetSteeringMessages is an optional callback drained at the top of each turn;
	// returned messages are injected before the model reasons (mid-run steering).
	// The consumer owns the source (channel, DB, SSE input) and its durability.
	GetSteeringMessages func(ctx context.Context) []Message
	// Goal, when non-empty, declares the condition under which this run may
	// stop (Claude Code /goal analog; see session.go). The completion contract is
	// appended to the system prompt, and a normal finish whose answer lacks a
	// STATUS: DONE or STATUS: BLOCKED sentinel is re-opened with a keep-going
	// nudge. Uncapped, but still bounded by MaxTurns / MaxToolCalls / the
	// budget gate, and a repeated identical answer breaks the loop with
	// StopReason "goal_stalled". Empty — the default — disables the gate.
	Goal string
	// BudgetGate is an optional per-turn ceiling check (#4). Consulted with the
	// run's accumulated usage at the top of each turn; returning true triggers a
	// one-turn graceful stop that summarizes and halts. nil leaves the run
	// uncapped (bounded only by MaxTurns / MaxToolCalls).
	BudgetGate func(ctx context.Context, u Usage) bool
	// Retry overrides the same-model backoff policy applied before escalation. nil
	// uses DefaultRetryPolicy(); a partial override fills its zero fields from it.
	Retry *RetryPolicy
	// PromptCacheKey, when set, opts every provider call into prompt caching under
	// this key (typically the session id). PromptCacheRetention hints the window
	// ("" | "short" | "long" | "24h"). Empty key leaves caching off — the default.
	PromptCacheKey       string
	PromptCacheRetention string
	// MaxTokens caps the model's output tokens per turn. 0 lets the provider use
	// its own default. Set this for agents that emit large artifacts so the
	// gateway's default cap doesn't truncate output with stop_reason:"length".
	MaxTokens int
	// ReasoningEffort, when set ("low" | "medium" | "high"), asks reasoning
	// models to spend that much thinking effort per turn (OpenAI-wire
	// reasoning_effort). Providers without the knob ignore it; empty sends
	// nothing.
	ReasoningEffort string
	// OutputSchema, when non-nil, constrains every text answer this agent
	// produces to the given JSON Schema (grammar-constrained decoding at the
	// provider: OpenAI response_format json_schema strict, Anthropic
	// structured-outputs output_format). Meant for verdict-shaped agents —
	// moderation / classification presets that must return machine-parseable
	// verdict×confidence JSON — not general chat: any plain-text turn must fit
	// the schema. Providers without the capability ignore it, so callers still
	// validate the answer. nil — the default — leaves output free-form.
	OutputSchema *OutputSchema
	// ToolChoice optionally constrains model tool use on every ordinary turn.
	// The zero value keeps provider defaults. Required/named choices are removed
	// automatically from the loop's borrowed tool-free finalization turn.
	ToolChoice ToolChoice
	// ParallelToolCalls asks capable providers whether they may emit several
	// tool calls in one assistant turn. nil omits the hint for compatibility.
	// AgentCore still executes only tools that independently opt into ParallelTool.
	ParallelToolCalls *bool
	// Extensions are the run capabilities this agent is built with — spill,
	// background jobs, session retrieval, delegation, the repeated-call
	// reminder, verify-on-stop, log-invariant observation, and whatever a
	// consumer writes next. Each is a value from a package under
	// feature/plugins/, and the loop reaches them ONLY through the interfaces
	// in extension.go: it never names one, so the set here is the complete
	// answer to "what can this agent do beyond the core loop?".
	//
	// Empty — the default — is a working agent. It reasons, calls tools, obeys
	// its policy, compacts, and logs; it just has no capability that a plugin
	// would have added.
	Extensions []ExtensionFactory
}

// New constructs an Agent from a Config.
//
// It is a plugin composition like any other: the Config is applied to a
// Registry through the same exported setters the plugin packages use, and the
// Agent is built from that Registry. Config stays the ergonomic front door for
// the common case; reach for Build with plugins from feature/plugins/... when
// you need to REPLACE a seam (your own governance plugin)
// rather than configure one.
//
// The permission policy is part of the executor, not a hook: every gated call
// is judged by it before any consumer BeforeToolCall hook runs.
func New(cfg Config) (*Agent, error) {
	return Build(configPlugin{cfg: cfg})
}

// Prompt runs a single interactive turn-loop from a user message and returns
// the result. task seeds skill selection and memory recall (defaults to the
// user input).
func (a *Agent) Prompt(ctx context.Context, userInput string) (RunResult, error) {
	return a.RunNative(ctx, NativeRun{Input: []Message{{Role: RoleUser, Content: userInput, Directive: true}}, Task: userInput})
}
