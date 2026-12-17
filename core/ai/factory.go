package ai

import (
	"context"
	"fmt"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

// New resolves a Spec into its vendor's model lister. The base URL and
// credential are the ones a run of the same row uses (NewNativeClient), so a
// list call checks what the run will see.
func New(spec Spec) (ModelLister, error) {
	vendor := NormalizeVendor(spec.Vendor)
	if v := NormalizeOAuthVendor(vendor); v != "" {
		vendor = v
	}
	if spec.BaseURL == "" && (vendor == "deepseek" || vendor == "opencode" || vendor == "opencode-zen" || vendor == "opencode-go") {
		spec.BaseURL = ProviderDefaultURL(vendor)
	}
	id := strings.TrimSpace(spec.ID)
	if id == "" {
		id = vendor
	}
	name := strings.TrimSpace(spec.Name)
	if name == "" {
		name = vendor
	}
	l := &lister{
		id: id, vendor: vendor, name: name,
		baseURL: strings.TrimRight(strings.TrimSpace(spec.BaseURL), "/"),
		apiKey:  spec.APIKey, http: spec.HTTP,
		capVendor: vendor,
	}
	compat := spec.Compat
	if compat.MaxTokensField == "" {
		compat = DefaultCompat()
	}
	switch vendor {
	case "openai":
		l.chatTools = support(compat.SupportsTools)
	case "google":
		// Gemini runs on Google's OpenAI-compatible surface with the stock compat.
		l.chatTools = protocol.CapabilitySupported
	case VendorOpenAIResponses, "anthropic":
	case VendorClaudeCode, VendorOpenAICodex, VendorGoogleAntigravity, VendorDevin, VendorXaiOAuth:
		// OAuth subscription vendors: no API key — the list call draws a live
		// token from the account pool, as a run does.
		if spec.TokenSource == nil {
			return nil, fmt.Errorf("ai: provider %q requires a TokenSource (OAuth account pool)", vendor)
		}
		l.tokens = spec.TokenSource
		l.oauthList = oauthModelLister(vendor, spec.HTTP, l.baseURL)
		if vendor == VendorXaiOAuth {
			l.chatTools = protocol.CapabilitySupported
		}
	default:
		if strings.TrimSpace(spec.BaseURL) == "" {
			return nil, fmt.Errorf("ai: provider %q requires a base URL", spec.Vendor)
		}
		// An OpenAI-compatible vendor keeps the name it was given, as its
		// native client does.
		l.capVendor = strings.ToLower(strings.TrimSpace(spec.Vendor))
		l.chatTools = support(compat.SupportsTools)
	}
	return l, nil
}

// oauthModelLister resolves the vendor's list-models call for an OAuth vendor:
// it takes an acquired account token and returns the vendor's live catalog.
func oauthModelLister(vendor string, http HTTPDoer, baseURL string) func(context.Context, OAuthToken) ([]Model, error) {
	switch vendor {
	case VendorClaudeCode:
		return func(ctx context.Context, tok OAuthToken) ([]Model, error) {
			return listClaudeCodeModels(ctx, http, baseURL, tok)
		}
	case VendorOpenAICodex:
		return func(ctx context.Context, tok OAuthToken) ([]Model, error) {
			return listCodexModels(ctx, http, baseURL, tok)
		}
	case VendorGoogleAntigravity:
		return func(ctx context.Context, tok OAuthToken) ([]Model, error) {
			return listAntigravityModels(ctx, http, baseURL, tok)
		}
	case VendorDevin:
		return func(ctx context.Context, tok OAuthToken) ([]Model, error) {
			return listDevinModels(ctx, http, baseURL, tok)
		}
	default: // VendorXaiOAuth
		return func(ctx context.Context, tok OAuthToken) ([]Model, error) {
			base := baseURL
			if base == "" {
				base = ProviderDefaultURL(VendorXaiOAuth)
			}
			raw, err := listModelsForVendor(ctx, http, "xai", base, tok.AccessToken)
			out := make([]Model, 0, len(raw))
			for _, m := range raw {
				out = append(out, Model{ID: m.ID, ContextWindow: m.ContextWindow, Capabilities: m.Capabilities})
			}
			return out, err
		}
	}
}

type lister struct {
	id, vendor, name, baseURL, apiKey string
	http                              HTTPDoer
	// capVendor is the vendor whose capability table describes the listed
	// models. chatTools is set for a Chat Completions vendor, whose Compat
	// decides Tools outright.
	capVendor string
	chatTools protocol.CapabilitySupport
	// tokens and oauthList are set only for OAuth vendors: the pool the list
	// call draws its credential from, and the vendor's lister.
	tokens    TokenSource
	oauthList func(ctx context.Context, tok OAuthToken) ([]Model, error)
}

func (l *lister) ListModels(ctx context.Context) ([]Model, error) {
	var listed []Model
	if l.oauthList != nil {
		// The outcome reports back to the pool, so a dead account rotates out.
		tok, err := l.tokens.Acquire(ctx)
		if err != nil {
			return nil, protocol.NewProviderError(l.vendor, nil, err.Error())
		}
		listed, err = l.oauthList(ctx, tok)
		l.tokens.Report(ctx, tok, err)
		if err != nil {
			return nil, err
		}
	} else {
		raw, err := listModelsForVendor(ctx, l.http, l.vendor, l.effectiveBaseURL(), l.apiKey)
		if err != nil {
			return nil, err
		}
		listed = make([]Model, 0, len(raw))
		for _, m := range raw {
			listed = append(listed, Model{ID: m.ID, ContextWindow: m.ContextWindow, Capabilities: m.Capabilities})
		}
	}
	out := make([]Model, 0, len(listed))
	for _, m := range listed {
		// The vendor's own figure wins; the table only fills a gap. A vendor that
		// starts reporting the window therefore takes over automatically, and a
		// stale table entry can never override a live one.
		window := m.ContextWindow
		if window <= 0 {
			window = ContextWindowFor(l.vendor, m.ID)
		}
		efforts := m.ReasoningEfforts
		if efforts == nil {
			efforts, _ = ReasoningEffortsFor(l.vendor, m.ID)
		}
		threshold := m.LongContextThreshold
		if threshold <= 0 {
			threshold = LongContextThresholdFor(l.vendor, m.ID)
		}
		out = append(out, Model{
			ProviderID:           l.id,
			ProviderVendor:       l.vendor,
			ProviderName:         l.name,
			ID:                   m.ID,
			ContextWindow:        window,
			ReasoningEfforts:     efforts,
			LongContextThreshold: threshold,
			Capabilities:         l.capabilities(m.ID).Overlay(m.Capabilities),
		})
	}
	return out, nil
}

// capabilities is the table's view of a model before the live list refines
// it. Every vendor's wire carries tools unless its Compat says otherwise.
func (l *lister) capabilities(model string) protocol.ModelCapabilities {
	caps := CapabilitiesFor(l.capVendor, model)
	if l.chatTools != protocol.CapabilityUnknown {
		caps.Tools = l.chatTools
	}
	if caps.Tools == protocol.CapabilityUnknown {
		caps.Tools = protocol.CapabilitySupported
	}
	return caps
}

func (l *lister) effectiveBaseURL() string {
	if l.baseURL != "" {
		return l.baseURL
	}
	switch l.vendor {
	case "anthropic":
		return defaultAnthropicBaseURL
	case "google":
		return defaultGoogleBaseURL
	default:
		return defaultOpenAIBaseURL
	}
}
