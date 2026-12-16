package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// ArgumentPreparer identifies a bundled native implementation of a tool's
// synchronous preparation hook. The worker rejects unknown identifiers; Go
// functions cannot be transported as synchronous JavaScript callbacks.
type ArgumentPreparer interface {
	ArgumentPreparation() string
}

// ToolOutcome is host audit/control data from one governed tool invocation.
// The engine owns the native transcript; these projections are for the server's traces,
// auxiliary context, and human-input workflow, not provider message replay.
type ToolOutcome struct {
	Trace              ToolTrace        `json:"trace"`
	Invocations        []ToolInvocation `json:"invocations,omitempty"`
	AdditionalContexts []Message        `json:"additionalContexts,omitempty"`
	Parked             bool             `json:"parked,omitempty"`
	// Approval marks a park requested by a permission gate (Decision.Ask): the
	// call did not run, and Trace.Args holds the approval question.
	Approval      bool                `json:"approval,omitempty"`
	QuestionID    string              `json:"questionId,omitempty"`
	ChildQuestion *ChildQuestionError `json:"childQuestion,omitempty"`
	Executed      bool                `json:"executed"`
	Terminate     bool                `json:"terminate,omitempty"`
}

// ChildQuestionError identifies a delegated run waiting for human input.
// It deliberately does not unwrap to ErrParked: the child's question is not
// the parent's tool arguments, and its answer belongs to the child's session.
// Native tool receipts retain this route even after the error is stringified.
type ChildQuestionError struct {
	SessionID  string          `json:"sessionId"`
	QuestionID string          `json:"questionId"`
	Question   json.RawMessage `json:"question"`
}

func (e *ChildQuestionError) Error() string { return "native child is waiting for a human answer" }

func copyChildQuestion(question *ChildQuestionError) *ChildQuestionError {
	if question == nil || strings.TrimSpace(question.SessionID) == "" || strings.TrimSpace(question.QuestionID) == "" {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(question.Question, &fields) != nil || fields == nil {
		return nil
	}
	copy := *question
	copy.Question = append(json.RawMessage(nil), question.Question...)
	return &copy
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
	return a.openTools(ctx, true)
}

func (a *Agent) openTools(ctx context.Context, jsonBindings bool, restoredGoal ...string) (*ToolHost, error) {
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
	owner := a.sessionID
	if owner == "" {
		owner = "run_" + newEntryID()
	}
	var err error
	var registry atomic.Pointer[ToolSet]
	registry.Store(a.tools)
	h.exts, err = beginExtensions(ctx, a.extensions, RunInfo{
		SessionID: a.sessionID, Owner: owner, ScopeID: a.def.ScopeID,
		Limits: a.limits, Depth: DelegationDepth(ctx), Durable: a.session != nil && a.sessionID != "",
		Session: a.session, Agent: a, Goal: goal,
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
	for _, name := range h.tools.Names() {
		tool, _ := h.tools.Get(name)
		if _, prepares := tool.(ArgPreparer); jsonBindings && prepares {
			if native, ok := tool.(ArgumentPreparer); !ok || native.ArgumentPreparation() == "" {
				return nil, fmt.Errorf("tool %q requires synchronous prepareArguments; supply a native tool implementation", name)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.ctx = WithRunSession(h.exts.runContext(ctx), a.sessionID)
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
		if slices.Contains(h.agent.seedDisabledTools, schema.Name) || h.toolDeferred(schema.Name) {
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
		tool, _ := h.tools.Get(schema.Name)
		if native, ok := tool.(ArgumentPreparer); ok {
			definition["agentrayPrepareArguments"] = native.ArgumentPreparation()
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
	if h.agent.sessionID != "" && toolInvocationScope(ctx) == "" {
		return nil, ToolOutcome{}, errors.New("durable native tool execution requires a recorded invocation scope")
	}
	ctx = WithRunSession(toolCallContext{Context: ctx, values: h.ctx}, h.agent.sessionID)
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
		if slices.Contains(h.agent.seedDisabledTools, name) {
			return false, "tool is disabled"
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
	case slices.Contains(h.agent.seedDisabledTools, call.Name):
		outcome = toolOutcome{trace: ToolTrace{CallID: call.ID, Tool: call.Name, Args: call.Arguments, Reason: "tool is disabled"}, message: toolResult(call, "tool is disabled")}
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
	if outcome.childQuestion != nil {
		// The child has already settled its ask. The parent parks on a routed
		// workflow, retaining the original spawn arguments for audit/replay.
		outcome.parked = true
		outcome.trace.Error = ""
		outcome.trace.ResultMeta = "waiting for child answer"
	}
	audit := ToolOutcome{Trace: outcome.trace, Invocations: outcome.invocations,
		AdditionalContexts: outcome.extra, Parked: outcome.parked, Approval: outcome.approval, Executed: outcome.executed,
		Terminate: outcome.terminate, ChildQuestion: outcome.childQuestion}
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

// QuestionFromEntry recognizes only a successfully settled governed parked
// effect. The physical effect ID is the workflow ID: provider call IDs may be
// reused by a later assistant turn and must not reuse a previous human answer.
func QuestionFromEntry(entry SessionEntry) (string, json.RawMessage, bool) {
	if entry.Kind != EntryNativeEffectDone && entry.Kind != EntryNativeDelegation {
		return "", nil, false
	}
	var receipt struct {
		ID     string `json:"effectId"`
		Result struct{ Details ToolOutcome }
	}
	if json.Unmarshal([]byte(entry.Content), &receipt) != nil {
		return "", nil, false
	}
	audit := receipt.Result.Details
	asked := audit.Approval || (audit.Executed && audit.Trace.Allowed)
	if receipt.ID == "" || audit.QuestionID != receipt.ID || !audit.Parked || !asked || audit.Trace.Error != "" || audit.Trace.CallID != entry.CallID || !json.Valid([]byte(audit.Trace.Args)) {
		return "", nil, false
	}
	if audit.ChildQuestion != nil {
		question := copyChildQuestion(audit.ChildQuestion)
		if question == nil {
			return "", nil, false
		}
		return receipt.ID, question.Question, true
	}
	return receipt.ID, json.RawMessage(audit.Trace.Args), true
}

// ResumeDelegation re-enters a retry-safe governed call with its original
// physical identity. Self-delegation then reattaches the original child,
// including any output-schema retry, instead of creating a new session.
func (h *ToolHost) ResumeDelegation(ctx context.Context, effectID string, original ToolOutcome, emit func(json.RawMessage) error) (json.RawMessage, ToolOutcome, error) {
	if effectID == "" || copyChildQuestion(original.ChildQuestion) == nil || !original.Parked || !original.Executed || !original.Trace.Allowed || original.Trace.Error != "" {
		return nil, ToolOutcome{}, errors.New("invalid parked delegation")
	}
	call := ToolCall{ID: original.Trace.CallID, Name: original.Trace.Tool, Arguments: original.Trace.Args}
	h.gate.RLock()
	safe := !h.closed && isRetrySafe(h.tools, call)
	h.gate.RUnlock()
	if !safe {
		return nil, ToolOutcome{}, errors.New("parked delegation is not retry-safe under the current tool contract")
	}
	params, err := json.Marshal(map[string]any{"toolCallId": call.ID, "toolName": call.Name, "args": json.RawMessage(call.Arguments)})
	if err != nil {
		return nil, ToolOutcome{}, err
	}
	return h.Execute(WithToolInvocationScope(ctx, effectID), params, emit)
}

// ChildQuestionFromEntry returns the route only for a settled, governed
// question receipt. Its first ID belongs to the parent; the route's ID belongs
// to the child and must never be substituted into the parent's answer ledger.
func ChildQuestionFromEntry(entry SessionEntry) (string, *ChildQuestionError, bool) {
	id, _, valid := QuestionFromEntry(entry)
	if !valid {
		return "", nil, false
	}
	var receipt struct {
		Result struct{ Details ToolOutcome }
	}
	if json.Unmarshal([]byte(entry.Content), &receipt) != nil {
		return "", nil, false
	}
	route := copyChildQuestion(receipt.Result.Details.ChildQuestion)
	return id, route, route != nil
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
