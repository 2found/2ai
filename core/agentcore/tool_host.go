package agentcore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// newEntryID returns a short random hex id for a run owner, parked question
// or invocation scope. It returns "" when the system has no randomness.
func newEntryID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}

// ToolOutcome is host audit/control data from one governed tool invocation.
// The engine owns the native transcript; these projections are for the server's traces,
// auxiliary context, and human-input workflow, not provider message replay.
type ToolOutcome struct {
	Trace              ToolTrace        `json:"trace"`
	Invocations        []ToolInvocation `json:"invocations,omitempty"`
	AdditionalContexts []Message        `json:"additionalContexts,omitempty"`
	Parked             bool             `json:"parked,omitempty"`
	QuestionID         string           `json:"questionId,omitempty"`
	Executed           bool             `json:"executed"`
	Terminate          bool             `json:"terminate,omitempty"`
}

// ToolHost exposes a composed Agent's governed tools to the native model loop.
// It owns the Agent's busy slot and extension resources until Close. The native
// run adapter connects its turn policies through the methods in native_lifecycle.go.
type ToolHost struct {
	agent         *Agent
	tools         *ToolSet
	exts          *extensionSet
	exempt        map[string]bool
	budget        *toolExecutionBudget
	ctx           context.Context
	cancel        context.CancelFunc
	gate          sync.RWMutex
	closed        bool
	goal          string
	baseSystem    string
	revisionMu    sync.Mutex
	committedGoal string
	finalizing    atomic.Bool
	lifecycle     atomic.Bool
	completed     atomic.Bool
	deferred      deferredTools
}

// OpenTools creates the run's effective tool registry without entering the Go
// model loop. The native host must close the worker before closing this host.
func (a *Agent) OpenTools(ctx context.Context) (*ToolHost, error) {
	return a.openTools(ctx)
}

func (a *Agent) openTools(ctx context.Context, restoredGoal ...string) (*ToolHost, error) {
	if !a.tryAcquire() {
		return nil, ErrBusy
	}
	goal := a.goal
	if len(restoredGoal) > 0 {
		goal = restoredGoal[0]
	}
	ctx, cancel := context.WithCancel(ctx)
	h := &ToolHost{agent: a, ctx: ctx, cancel: cancel, goal: goal, committedGoal: goal, budget: newToolExecutionBudget(a.limits.MaxToolCalls)}
	ok := false
	defer func() {
		if !ok {
			cancel()
			if h.exts != nil {
				h.exts.closeRun()
			}
			a.release()
		}
	}()
	owner := "run_" + newEntryID()
	var err error
	var registry atomic.Pointer[ToolSet]
	registry.Store(a.tools)
	h.exts, err = beginExtensions(ctx, a.extensions, RunInfo{
		Owner: owner, ScopeID: a.def.ScopeID,
		Limits: a.limits, Depth: DelegationDepth(ctx), Agent: a, Goal: goal,
		Bookkeeping: func(name string) bool { return isBookkeeping(registry.Load(), name) },
	}, a.hooks.report)
	if err != nil {
		return nil, err
	}
	contributed, exempt := h.exts.contributedTools()
	if len(a.def.enabledSkills()) > 0 {
		skill := newReadSkillTool(a.def)
		contributed = append([]Tool{skill}, contributed...)
		h.budget.skill = skill.reads
	}
	if h.tools, err = a.tools.withNew(contributed...); err != nil {
		return nil, err
	}
	registry.Store(h.tools)
	h.exempt = exempt
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.ctx = h.exts.runContext(ctx)
	// Native calls need an explicit commit boundary even without a store. A
	// session callback supplies it on the invocation context, taking precedence.
	h.ctx = WithGoalRevisionRecorder(h.ctx, func(context.Context, GoalRevision) error {
		return errors.New("native goal revision requires a session recorder")
	})
	ok = true
	return h, nil
}

// Definitions returns policy-filtered native AgentTool definitions. The native
// engine applies its own batch scheduling; unmarked Go tools request sequential mode.
func (h *ToolHost) Definitions(ctx context.Context) (json.RawMessage, error) {
	h.gate.RLock()
	defer h.gate.RUnlock()
	if h.closed {
		return nil, errors.New("tool host is closed")
	}
	permitted := h.agent.effectivePolicy(ctx).PermittedTools(ctx, h.tools.Names())
	definitions := make([]map[string]any, 0)
	for _, schema := range h.tools.Schemas() {
		if h.toolDeferred(schema.Name) {
			continue
		}
		if !slices.Contains(permitted, schema.Name) && !gateExemptTools[schema.Name] && !h.exempt[schema.Name] {
			continue
		}
		if h.agent.schemaTransform != nil {
			schema = h.agent.schemaTransform(schema)
		}
		mode := "sequential"
		if isParallelTool(h.tools, ToolCall{Name: schema.Name}) {
			mode = "parallel"
		}
		parameters := schema.Parameters
		if parameters == nil {
			// An absent Go schema means unconstrained arguments. Pi expects a
			// JSON Schema object; null crashes native provider schema traversal.
			parameters = map[string]any{}
		}
		definition := map[string]any{
			"name": schema.Name, "label": schema.Name, "description": schema.Description,
			"parameters": parameters, "executionMode": mode,
		}
		definitions = append(definitions, definition)
	}
	return json.Marshal(definitions)
}

// Execute runs one native tool call through governed dispatch. The second result carries host
// workflow data that the enclosing server must handle at its event boundary.
// No provider message is decoded or reconstructed here.
func (h *ToolHost) Execute(ctx context.Context, params json.RawMessage, emit func(json.RawMessage) error) (json.RawMessage, ToolOutcome, error) {
	h.gate.RLock()
	defer h.gate.RUnlock()
	if h.closed {
		return nil, ToolOutcome{}, errors.New("tool host is closed")
	}
	var input struct {
		ID   string          `json:"toolCallId"`
		Name string          `json:"toolName"`
		Args json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal(params, &input); err != nil {
		return nil, ToolOutcome{}, err
	}
	if input.ID == "" || input.Name == "" || !json.Valid(input.Args) {
		return nil, ToolOutcome{}, errors.New("invalid native tool invocation")
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.ctx, cancel)
	defer func() { stop(); cancel() }()
	if h.ctx.Err() != nil {
		return nil, ToolOutcome{}, h.ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, ToolOutcome{}, err
	}
	ctx = toolCallContext{Context: ctx, values: h.ctx}
	record, _ := ctx.Value(goalRevisionRecorderKey{}).(goalRevisionRecorder)
	ctx = WithGoalRevisionRecorder(ctx, func(revisionCtx context.Context, revision GoalRevision) error {
		h.revisionMu.Lock()
		defer h.revisionMu.Unlock()
		if record == nil || revision.Previous != strings.TrimSpace(h.committedGoal) {
			return errors.New("native goal revision differs from the committed host contract")
		}
		if err := record(revisionCtx, revision); err != nil {
			return err
		}
		h.committedGoal = revision.Goal
		return nil
	})
	ctx = withToolExecutionBudget(ctx, h.budget)
	ctx = withToolBridgeGuard(ctx, func(name string) (bool, string) {
		if h.finalizing.Load() {
			return false, "run is finalizing"
		}
		return true, ""
	})
	call := ToolCall{ID: input.ID, Name: input.Name, Arguments: string(input.Args)}
	release, charged := func() {}, false
	reserve := func() (ok bool) {
		ok, charged, release = h.budget.reserveCall(call.Name, call.Arguments)
		return ok
	}
	var outcome toolOutcome
	switch {
	case h.finalizing.Load():
		outcome = toolOutcome{trace: ToolTrace{CallID: call.ID, Tool: call.Name, Args: call.Arguments, Reason: "run is finalizing"}, message: toolResult(call, "run is finalizing")}
	case !reserve():
		outcome = toolOutcome{trace: ToolTrace{CallID: call.ID, Tool: call.Name, Args: call.Arguments, Reason: "tool-call budget exhausted"}, message: toolResult(call, "tool-call budget exhausted")}
	default:
		var update func(ToolCall, string)
		if emit != nil {
			update = func(_ ToolCall, partial string) {
				value, _ := json.Marshal(map[string]any{"content": []any{map[string]any{"type": "text", "text": partial}}})
				if err := emit(value); err != nil {
					cancel()
				}
			}
		}
		outcome = h.agent.runToolCall(ctx, h.exts, h.exempt, h.tools, call, h.agent.limits, update)
		if !outcome.executed {
			release()
		} else if left := h.budget.left(); charged && left > 0 && left <= budgetNoticeAt {
			outcome.message = withBudgetNotice(outcome.message, left)
		}
	}
	audit := ToolOutcome{Trace: outcome.trace, Invocations: outcome.invocations,
		AdditionalContexts: outcome.extra, Parked: outcome.parked, Executed: outcome.executed,
		Terminate: outcome.terminate}
	if outcome.parked {
		audit.QuestionID = toolInvocationScope(ctx)
		if audit.QuestionID == "" {
			audit.QuestionID = newEntryID()
		}
		// Parking is a host workflow. Pi completes its normal immutable tool
		// result; a later human answer is a new native user message.
		outcome.message.Content = "Waiting for the user's answer."
		audit.Terminate = true
	}
	if err := ctx.Err(); err != nil {
		return nil, audit, err
	}
	content := make([]any, 0, 1+len(outcome.message.ContentParts))
	if outcome.message.Content != "" {
		content = append(content, map[string]any{"type": "text", "text": outcome.message.Content})
	}
	for _, part := range outcome.message.ContentParts {
		switch part.Type {
		case ContentPartText:
			content = append(content, map[string]any{"type": "text", "text": part.Text})
		case ContentPartImage:
			content = append(content, map[string]any{"type": "image", "mimeType": part.MIMEType, "data": part.Data})
		}
	}
	value, err := json.Marshal(map[string]any{"content": content, "details": audit,
		"isError": !outcome.parked && (outcome.trace.Error != "" || !outcome.trace.Allowed), "terminate": audit.Terminate})
	return value, audit, err
}

// Keep per-call cancellation and fencing values while inheriting extensions
// from the long-lived run context. Rebuilding RunContext per tool would tie
// background jobs to a callback that ends as soon as their launch returns.
type toolCallContext struct {
	context.Context
	values context.Context
}

func (c toolCallContext) Value(key any) any {
	if value := c.Context.Value(key); value != nil {
		return value
	}
	return c.values.Value(key)
}

// Close cancels host work and waits for admitted tool callbacks before releasing
// extension resources and the Agent's busy slot. It is safe to call repeatedly.
func (h *ToolHost) Close() error {
	h.cancel()
	h.gate.Lock()
	defer h.gate.Unlock()
	if !h.closed {
		h.closed = true
		h.exts.closeRun()
		h.agent.release()
	}
	return nil
}
