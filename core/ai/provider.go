package ai

import (
	"context"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

// Model is one entry from a provider's live list-models response. IDs are
// whatever the vendor returned — never a hardcoded catalog.
type Model struct {
	// API and Provider identify Pi's wire implementation and provider separately.
	// Input declares supported modalities for transcript replay. The workspace
	// catalog fields below remain available to existing Go callers.
	API            string   `json:"api,omitempty"`
	Provider       string   `json:"provider,omitempty"`
	Input          []string `json:"input,omitempty"`
	ProviderID     string   `json:"provider_id"`
	ProviderVendor string   `json:"provider_vendor"`
	ProviderName   string   `json:"provider_name"`
	ID             string   `json:"id"`
	// ContextWindow is the model's input window in tokens: the vendor's own
	// figure when its list-models response carried one, otherwise this package's
	// fallback, otherwise 0 for "unknown". It is what the compaction budget is
	// capped against, so 0 must stay distinguishable from a real number.
	ContextWindow int `json:"context_window,omitempty"`
	// ReasoningEfforts are the effort levels the model serves, weakest first:
	// the vendor's own when its list said, otherwise ReasoningEffortsFor. Nil
	// (null) is unknown; empty is a model that reasons without a level.
	ReasoningEfforts []string `json:"reasoning_efforts"`
	// LongContextThreshold is the input size past which the model bills at a
	// higher rate (LongContextThresholdFor), or 0 for a flat or unknown price.
	LongContextThreshold int `json:"long_context_threshold,omitempty"`
	// Capabilities is sparse tri-state metadata. Missing fields mean unknown,
	// not unsupported; explicit live discovery values refine adapter defaults.
	Capabilities protocol.ModelCapabilities `json:"capabilities,omitempty"`
}

// ModelLister is a provider row's live model list: what New returns.
type ModelLister interface {
	ListModels(ctx context.Context) ([]Model, error)
}

// Spec names a provider row whose models New lists. Vendor is openai |
// openai-responses | anthropic | google | gemini, an OAuth subscription vendor
// (claude-code | openai-codex | google-antigravity | devin | xai-oauth), or any
// OpenAI-compatible name (which requires BaseURL). ID is the caller's stable
// handle (a workspace provider row id); empty ID falls back to Vendor.
type Spec struct {
	ID      string
	Vendor  string
	Name    string
	APIKey  string
	BaseURL string
	HTTP    HTTPDoer
	// Compat describes an OpenAI-compatible vendor; its SupportsTools sets the
	// listed models' Tools capability. A zero MaxTokensField uses DefaultCompat.
	Compat Compat
	// TokenSource is the OAuth account pool a subscription vendor draws
	// per-request credentials from. Required for OAuth vendors, ignored by
	// the rest.
	TokenSource TokenSource
}

// NormalizeVendor maps aliases onto the built-in vendor ids.
func NormalizeVendor(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "openai":
		return "openai"
	case "openai-responses", "openai-response", "responses":
		return VendorOpenAIResponses
	case "anthropic":
		return "anthropic"
	case "google", "gemini":
		return "google"
	case "openai-compat", "openai-compatible", "compat":
		return "openai-compat"
	default:
		return strings.ToLower(strings.TrimSpace(v))
	}
}
