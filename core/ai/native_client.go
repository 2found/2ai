package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
)

// NativeClient binds host credentials and endpoint defaults to the lossless
// stream API. Credentials stay in the client, never in checkpointed models.
type NativeClient struct {
	spec                    ClientSpec
	api, provider, endpoint string
	compat                  map[string]any
}

func NewNativeClient(spec ClientSpec) (*NativeClient, error) {
	c := &NativeClient{spec: spec}
	vendor := NormalizeVendor(spec.Name)
	// OAuth alias ids (e.g. "devin-agent", "claudecode") name the same vendors.
	if alias := NormalizeOAuthVendor(vendor); alias != "" {
		vendor = alias
	}
	switch vendor {
	case VendorXaiOAuth:
		c.api, c.provider, c.endpoint = "openai-completions", vendor, strings.TrimRight(spec.BaseURL, "/")
		if c.endpoint == "" {
			c.endpoint = "https://api.x.ai/v1"
		}
	case VendorGoogleAntigravity:
		c.api, c.provider, c.endpoint = vendor, vendor, strings.TrimRight(spec.BaseURL, "/")
		defaults := c.endpoint == ""
		if defaults {
			c.endpoint = "https://daily-cloudcode-pa.googleapis.com"
		}
		c.compat = map[string]any{"antigravityDefaultEndpoints": defaults}
	case VendorClaudeCode:
		c.api, c.provider, c.endpoint = "anthropic-messages", vendor, strings.TrimRight(spec.BaseURL, "/")
		if c.endpoint == "" {
			c.endpoint = "https://api.anthropic.com"
		}
	case VendorOpenAICodex:
		c.api, c.provider, c.endpoint = "openai-codex-responses", vendor, strings.TrimRight(spec.BaseURL, "/")
		if c.endpoint == "" {
			c.endpoint = "https://chatgpt.com/backend-api"
		}
	case VendorDevin:
		c.api, c.provider, c.endpoint = "devin-agent", vendor, strings.TrimRight(spec.BaseURL, "/")
		if c.endpoint == "" {
			c.endpoint = DevinDefaultBaseURL
		}
	default:
		var err error
		if c.api, c.provider, c.endpoint, c.compat, err = apiKeyWire(spec); err != nil {
			return nil, err
		}
	}
	if IsOAuthVendor(vendor) && spec.TokenSource == nil {
		return nil, errors.New("ai: native OAuth client requires an account pool")
	}
	endpoint, err := url.Parse(c.endpoint)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return nil, errors.New("ai: native endpoint must be an HTTP(S) URL without credentials")
	}
	return c, nil
}

// apiKeyWire resolves an API-key vendor's native wire: the API, the provider
// identity, the endpoint and the compat flags. The vendor is the ClientSpec
// name as given (trimmed, lower-cased), so an alias that NormalizeVendor would
// fold ("responses", "compat") is an OpenAI-compatible vendor of that name.
func apiKeyWire(spec ClientSpec) (api, provider, endpoint string, compat map[string]any, err error) {
	name := strings.ToLower(strings.TrimSpace(spec.Name))
	baseURL := spec.BaseURL
	maxTokensField := spec.Compat.MaxTokensField
	if maxTokensField == "" {
		maxTokensField = DefaultCompat().MaxTokensField
	}
	switch name {
	case "", "openai":
		provider = "openai"
	case VendorOpenAIResponses:
		base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
		if base == "" {
			base = defaultOpenAIBaseURL
		}
		return "openai-responses", name, strings.TrimSuffix(base, "/responses"), nil, nil
	case "anthropic":
		if strings.TrimSpace(baseURL) == "" {
			baseURL = defaultAnthropicBaseURL
		}
		return "anthropic-messages", name, strings.TrimRight(baseURL, "/"), nil, nil
	case "deepseek", "opencode", "opencode-zen", "opencode-go":
		provider = name
		if baseURL == "" {
			baseURL = ProviderDefaultURL(name)
		}
	case "google", "gemini":
		// Gemini on Google's OpenAI-compatible surface. An explicit BaseURL
		// overrides the default endpoint (e.g. a regional proxy); the compat is
		// always the stock one.
		provider, maxTokensField = "google", DefaultCompat().MaxTokensField
		baseURL = defaultGeminiBaseURL
		if b := strings.TrimSpace(spec.BaseURL); b != "" {
			baseURL = b
		}
	default:
		// OpenAI-compatible vendors are config, not code: a caller-supplied
		// base_url + compat. The vendor keeps its identity so traces and tiers
		// attribute to it, not to "openai".
		if spec.Compat.MaxTokensField == "" || strings.TrimSpace(baseURL) == "" {
			return "", "", "", nil, fmt.Errorf("ai: unknown provider %q", spec.Name)
		}
		provider = name
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultOpenAIBaseURL
	}
	endpoint = strings.TrimRight(baseURL, "/")
	compat = map[string]any{"maxTokensField": maxTokensField}
	// Every native candidate is reasoning-capable, which selects the
	// "developer" instruction role. OpenAI-compatible gateways may drop that
	// role silently, so the model runs with no system prompt — persona and
	// guardrails included. Only OpenAI's own API gets it.
	if !isOpenAIAPI(endpoint) {
		compat["supportsDeveloperRole"] = false
	}
	return "openai-completions", provider, endpoint, compat, nil
}

// Candidate resolves a model for the AI fallback provider. ContextWindow is a
// host limit; the model metadata and opaque native messages survive checkpoints.
func (c *NativeClient) Candidate(id string, contextWindow int) (FallbackCandidate, error) {
	if strings.TrimSpace(id) == "" {
		return FallbackCandidate{}, errors.New("ai: native model ID is required")
	}
	capabilities := CapabilitiesFor(c.provider, id)
	maxTokens := capabilities.MaxOutputTokens
	if maxTokens <= 0 {
		maxTokens = 16384
	}
	cost := listCost(c.provider, id)
	if mp, ok := c.spec.Prices[id]; ok {
		cost = hostCost(mp)
	}
	model, err := json.Marshal(map[string]any{"id": id, "name": id, "agentrayProviderId": c.spec.SessionScope, "provider": c.provider, "api": c.api, "baseUrl": c.endpoint, "contextWindow": contextWindow, "maxTokens": maxTokens, "reasoning": true, "thinkingLevelMap": thinkingLevelsFor(c.provider, c.endpoint, id), "input": []string{"text", "image"}, "cost": cost, "compat": c.compat})
	if err != nil {
		return FallbackCandidate{}, err
	}
	return FallbackCandidate{Model: slices.Clone(model), Stream: func(ctx context.Context, requested json.RawMessage, transcript TranscriptContext, options map[string]any) (*AssistantMessageEventStream, error) {
		// A bound credential must never be redirected by model mutation.
		if string(requested) != string(model) {
			return nil, &PreparationError{Cause: errors.New("ai: native client model binding changed")}
		}
		controls := maps.Clone(options)
		if controls == nil {
			controls = map[string]any{}
		}
		controls["apiKey"] = c.spec.APIKey
		if c.spec.FirstTokenTimeout != 0 && !hasFirstTokenTimeout(ctx) {
			ctx = WithFirstTokenTimeout(ctx, c.spec.FirstTokenTimeout)
		}
		return (NativeProvider{Tokens: c.spec.TokenSource}).Stream(ctx, requested, transcript, controls)
	}}, nil
}

// hostThinkingLevels declares xhigh and max, which the pi-derived option
// builders otherwise lower to high for a model that does not list them. A
// native candidate is a model the host names, so the host chooses its level,
// as it already decides that the model reasons; a level the model refuses is
// dropped as before.
var hostThinkingLevels = map[string]string{"xhigh": "xhigh", "max": "max"}

// thinkingLevelsFor adds how a model is told not to reason when it reasons
// unless told. DeepSeek behind an OpenCode gateway speaks the OpenAI format,
// which sends nothing for "off", so the model reasoned anyway: a bounded
// auxiliary call (memory consolidation's 2048 tokens) spent its whole budget
// thinking and returned no answer. The gateway honors reasoning_effort "none"
// (and thinking disabled); "minimal" and enable_thinking are ignored
// (measured 2026-12-09).
func thinkingLevelsFor(provider, endpoint, id string) map[string]string {
	gateway := strings.HasPrefix(provider, "opencode") || strings.Contains(endpoint, "opencode.ai")
	if !gateway || !strings.HasPrefix(strings.ToLower(id), "deepseek") {
		return hostThinkingLevels
	}
	levels := maps.Clone(hostThinkingLevels)
	levels["off"] = "none"
	return levels
}

func isOpenAIAPI(endpoint string) bool {
	u, err := url.Parse(endpoint)
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}
