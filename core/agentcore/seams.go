package agentcore

import (
	"context"

	"github.com/2found/2ai/core/ai"
)

// ModelPlugin installs the model spine into a Registry.
type ModelPlugin struct {
	NativeProvider    *ai.FallbackProvider
	Model             string
	ContextWindow     int
	Retry             *RetryPolicy
	MaxTokens         int
	ReasoningEffort   string
	OutputSchema      *OutputSchema
	ToolChoice        ToolChoice
	ParallelToolCalls *bool
	PromptCacheKey    string
	CacheRetention    string
}

// Name identifies the plugin.
func (ModelPlugin) Name() string { return "model" }

// Register claims the model seam and decoding knobs.
func (p ModelPlugin) Register(r *Registry) error {
	if p.NativeProvider != nil {
		if err := r.SetNativeProvider(p.NativeProvider); err != nil {
			return err
		}
	}
	if err := r.SetModel(p.Model); err != nil {
		return err
	}
	if p.ContextWindow > 0 {
		if err := r.SetContextWindow(p.ContextWindow); err != nil {
			return err
		}
	}
	if p.Retry != nil {
		if err := r.SetRetry(*p.Retry); err != nil {
			return err
		}
	}
	if p.MaxTokens != 0 {
		if err := r.SetMaxTokens(p.MaxTokens); err != nil {
			return err
		}
	}
	if p.ReasoningEffort != "" {
		if err := r.SetReasoningEffort(p.ReasoningEffort); err != nil {
			return err
		}
	}
	if p.OutputSchema != nil {
		if err := r.SetOutputSchema(p.OutputSchema); err != nil {
			return err
		}
	}
	if p.ToolChoice != (ToolChoice{}) {
		if err := r.SetToolChoice(p.ToolChoice); err != nil {
			return err
		}
	}
	if p.ParallelToolCalls != nil {
		if err := r.SetParallelToolCalls(*p.ParallelToolCalls); err != nil {
			return err
		}
	}
	if p.PromptCacheKey != "" {
		return r.SetPromptCache(p.PromptCacheKey, p.CacheRetention)
	}
	return nil
}

// DefinitionPlugin installs identity, limits, and host environment into a Registry.
type DefinitionPlugin struct {
	Definition AgentDefinition
	Limits     *Limits
	Env        *Env
}

// Name identifies the plugin.
func (DefinitionPlugin) Name() string { return "definition" }

// Register claims the definition, limits, and env seams.
func (p DefinitionPlugin) Register(r *Registry) error {
	if !p.Definition.IsZero() {
		if err := r.SetDefinition(p.Definition); err != nil {
			return err
		}
	}
	if p.Limits != nil {
		if err := r.SetLimits(*p.Limits); err != nil {
			return err
		}
	}
	if p.Env != nil {
		if err := r.SetEnv(*p.Env); err != nil {
			return err
		}
	}
	return nil
}

// PolicyPlugin installs the permission gate into a Registry.
type PolicyPlugin struct {
	Policy Policy
}

// Name identifies the plugin.
func (PolicyPlugin) Name() string { return "policy" }

// Register claims the policy seam.
func (p PolicyPlugin) Register(r *Registry) error { return r.SetPolicy(p.Policy) }

// ToolsPlugin contributes tools to a Registry.
type ToolsPlugin struct {
	Label string
	Tools []Tool
}

// Name identifies the plugin.
func (p ToolsPlugin) Name() string {
	if p.Label != "" {
		return "tools:" + p.Label
	}
	return "tools"
}

// Register adds the tools.
func (p ToolsPlugin) Register(r *Registry) error { return r.AddTools(p.Tools...) }

// ToolsFromSet builds a ToolsPlugin from an existing ToolSet.
func ToolsFromSet(ts *ToolSet) ToolsPlugin {
	if ts == nil {
		return ToolsPlugin{}
	}
	return ToolsPlugin{Tools: toolsOf(ts)}
}

// HooksPlugin contributes consumer lifecycle hooks to a Registry.
type HooksPlugin struct {
	Label    string
	Hooks    Hooks
	Priority Priority
}

// Name identifies the plugin.
func (p HooksPlugin) Name() string {
	if p.Label != "" {
		return "hooks:" + p.Label
	}
	return "hooks"
}

// Register adds the hooks.
func (p HooksPlugin) Register(r *Registry) error {
	r.AddHooks(p.Priority, p.Hooks)
	return nil
}

// BudgetPlugin installs the per-turn spend ceiling into a Registry.
type BudgetPlugin struct {
	Gate func(ctx context.Context, u Usage) bool
}

// Name identifies the plugin.
func (BudgetPlugin) Name() string { return "budget" }

// Register claims the budget gate.
func (p BudgetPlugin) Register(r *Registry) error {
	if p.Gate != nil {
		return r.SetBudgetGate(p.Gate)
	}
	return nil
}

// CompactionPlugin installs context compaction settings and the standalone
// summary model into a Registry.
type CompactionPlugin struct {
	Settings *CompactionSettings
	// Provider, when set, answers the standalone summary call instead of the
	// run's own models.
	Provider *ai.FallbackProvider
}

// Name identifies the plugin.
func (CompactionPlugin) Name() string { return "compaction" }

// Register claims the compaction seams.
func (p CompactionPlugin) Register(r *Registry) error {
	if p.Settings != nil {
		if err := r.SetCompaction(*p.Settings); err != nil {
			return err
		}
	}
	if p.Provider != nil {
		return r.SetCompactionModel(p.Provider)
	}
	return nil
}

// SteeringPlugin installs the mid-run steering queue into a Registry.
type SteeringPlugin struct {
	Steer func(ctx context.Context) []Message
}

// Name identifies the plugin.
func (SteeringPlugin) Name() string { return "steering" }

// Register claims the steering seam.
func (p SteeringPlugin) Register(r *Registry) error {
	if p.Steer != nil {
		return r.SetSteeringSource(p.Steer)
	}
	return nil
}
