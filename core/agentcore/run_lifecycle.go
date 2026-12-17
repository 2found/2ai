package agentcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// RunController may stop at a settled turn boundary, before another provider
// request. A nonempty reason suspends execution without a synthetic wrap-up.
// Unlike StopInterceptor this also runs after tool turns and before turn one.
// Usage includes child/reviewer work. Controllers must not perform workload effects.
type RunController interface {
	ControlRun(context.Context, StepInfo) (reason string, err error)
}

// RunCommandHandler accepts host-authorized commands after checkpoint restore.
// Commands are never inferred from transcript text by the kernel.
type RunCommandHandler interface {
	HandleRunCommand(context.Context, json.RawMessage) (json.RawMessage, error)
}

// RunFinalizer settles plugin state in reverse registration order before it is checkpointed. Result is a
// read-only snapshot; failure describes the primary execution error. Returning
// an error prevents the host from treating the checkpoint as successful.
type RunFinalizer interface {
	FinalizeRun(context.Context, RunResult, error) error
}

// ControlRun checks the composed controllers without executing a provider.
func (h *ToolHost) ControlRun(ctx context.Context, info StepInfo) (string, error) {
	h.gate.RLock()
	defer h.gate.RUnlock()
	if h.closed {
		return "", errors.New("tool host is closed")
	}
	return h.controlRun(ctx, info)
}
func (h *ToolHost) controlRun(ctx context.Context, info StepInfo) (string, error) {
	info.Usage = info.Usage.Add(h.agent.peekChildUsage())
	for _, ext := range h.exts.all {
		if c, ok := ext.(RunController); ok {
			var reason string
			var err error
			if panicErr := safe(func() { reason, err = c.ControlRun(ctx, info) }); panicErr != nil {
				return "", panicErr
			}
			if err != nil {
				return "", fmt.Errorf("control %s: %w", ext.Name(), err)
			}
			if reason != "" {
				return reason, nil
			}
		}
	}
	return "", nil
}

// runCommands hands each host command to the extension it names, in name
// order, and collects their results. A command for an extension that takes
// none is an error.
func (h *ToolHost) runCommands(ctx context.Context, commands map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	results := make(map[string]json.RawMessage)
	for _, name := range slices.Sorted(maps.Keys(commands)) {
		var handler RunCommandHandler
		for _, ext := range h.exts.all {
			if ext.Name() == name {
				handler, _ = ext.(RunCommandHandler)
				break
			}
		}
		if handler == nil {
			return results, fmt.Errorf("extension %q does not accept run commands", name)
		}
		raw, err := handler.HandleRunCommand(ctx, commands[name])
		if err != nil {
			return results, fmt.Errorf("command %s: %w", name, err)
		}
		results[name] = raw
	}
	return results, nil
}
