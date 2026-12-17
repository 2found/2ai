package ai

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
}
