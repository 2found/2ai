package ai

const (
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	// defaultGeminiBaseURL is Google's OpenAI-compatible surface for the Gemini
	// API (chat completions + tools + streaming on the OpenAI wire).
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
	// VendorOpenAIResponses is the vendor id of a provider row fixed to the
	// public OpenAI Responses API rather than Chat Completions.
	VendorOpenAIResponses = "openai-responses"
)

// Compat is the per-vendor capability table. Most "providers" are the OpenAI
// completions API at a different base URL plus a few flags (pi-ai pattern), so
// an OpenAI-compatible vendor is config, not new code.
type Compat struct {
	// MaxTokensField is "max_tokens" or "max_completion_tokens".
	MaxTokensField string
	// SupportsTools indicates the vendor accepts the tools/tool_calls fields.
	SupportsTools bool
}

// DefaultCompat is the stock OpenAI behavior.
func DefaultCompat() Compat {
	return Compat{MaxTokensField: "max_tokens", SupportsTools: true}
}
