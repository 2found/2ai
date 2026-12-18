package ai

import "time"

// ClientSpec is the resolved configuration for a native client: vendor name,
// decrypted key, and an optional base-URL override. NewNativeClient binds it
// to the lossless stream API; Spec is the separate model-listing counterpart.
type ClientSpec struct {
	Name    string // "openai" | "anthropic" | an OAuth vendor | any OpenAI-compatible vendor
	APIKey  string
	BaseURL string
	Compat  Compat // optional; zero value falls back to the vendor default
	// SessionScope names the configured provider row, distinguishing rows that
	// use the same vendor/base URL. Native candidates carry it as the model's
	// agentrayProviderId.
	SessionScope string
	// TokenSource is the OAuth account pool a subscription vendor
	// (claude-code | openai-codex | google-antigravity | devin | xai-oauth)
	// draws per-request credentials from. Required for those vendors, ignored
	// by the rest.
	TokenSource TokenSource
	// Prices are the host's own per-model rates, keyed by the exact model name
	// the host asks this client for. A gateway serves models under aliases and
	// a subscription has no per-token price, so neither has a list price; the
	// host names the rate (or an equivalent one) it wants usage priced at. An
	// entry beats the vendor's list price; a zero entry is a model that is free.
	// A model with no entry keeps its list price, if its vendor has one, else
	// stays unpriced.
	Prices Pricing
	// FirstTokenTimeout bounds each streamed request of this client from
	// sending it to its first stream event, response headers included. Zero
	// means DefaultFirstTokenTimeout; a negative value turns the deadline off.
	// A deadline set on the request's context (WithFirstTokenTimeout) wins.
	FirstTokenTimeout time.Duration
}
