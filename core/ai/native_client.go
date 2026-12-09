package ai

import (
	"context"
	"encoding/json"
	"errors"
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
		// Share established vendor/compat defaults with the existing client factory;
		// execution below uses only native transports.
		client, err := NewClient(spec)
		if err != nil {
			return nil, err
		}
		c.provider = client.Name()
		switch p := client.(type) {
		case *OpenAIProvider:
			c.api, c.endpoint = "openai-completions", p.BaseURL
			c.compat = map[string]any{"maxTokensField": p.Compat.MaxTokensField}
			// Every native candidate is reasoning-capable, which selects the
			// "developer" instruction role. OpenAI-compatible gateways may drop
			// that role silently, so the model runs with no system prompt —
			// persona and guardrails included. Only OpenAI's own API gets it.
			if !isOpenAIAPI(p.BaseURL) {
				c.compat["supportsDeveloperRole"] = false
			}
		case *OpenAIResponsesProvider:
			c.api, c.endpoint = "openai-responses", strings.TrimSuffix(p.BaseURL, "/responses")
		case *AnthropicProvider:
			c.api, c.endpoint = "anthropic-messages", p.BaseURL
		default:
			return nil, errors.New("ai: client has no native transport")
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
	model, err := json.Marshal(map[string]any{"id": id, "name": id, "agentrayProviderId": c.spec.SessionScope, "provider": c.provider, "api": c.api, "baseUrl": c.endpoint, "contextWindow": contextWindow, "maxTokens": maxTokens, "reasoning": true, "thinkingLevelMap": thinkingLevelsFor(c.provider, c.endpoint, id), "input": []string{"text", "image"}, "cost": listCost(c.provider, id), "compat": c.compat})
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
		return (NativeProvider{Tokens: c.spec.TokenSource}).Stream(ctx, requested, transcript, controls)
	}}, nil
}

// hostThinkingLevels declares xhigh and max, which the pi-derived option
// builders otherwise lower to high for a model that does not list them. A
// native candidate is a model the host names, so the host chooses its level,
// as it already decides that the model reasons; a level the model refuses is
// dropped by the provider session as before.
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
