package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

const (
	// codexBaseURL is the ChatGPT backend the Codex OAuth subscription speaks:
	// the Responses API under /backend-api/codex, not api.openai.com.
	codexBaseURL = "https://chatgpt.com/backend-api"
	// codexClientVersion is the pinned @openai/codex client version. The backend
	// version-gates model availability against it on both /models and
	// /responses, so an older pin silently hides newer SKUs.
	codexClientVersion = "0.153.0"
)

// listCodexModels calls GET {base}/codex/models?client_version=…, falling back
// to {base}/models, with the same client headers as a chat request. The
// response is either {models:[…]} or {data:[…]}; each entry's slug (or id) is
// the model id and context_window, when present, is the input window.
func listCodexModels(ctx context.Context, client HTTPDoer, baseURL string, tok OAuthToken) ([]Model, error) {
	if client == nil {
		client = defaultHTTP()
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = codexBaseURL
	}
	var lastErr error
	for _, path := range []string{"/codex/models", "/models"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet,
			base+path+"?client_version="+codexClientVersion, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		if tok.ProviderAccountID != "" {
			req.Header.Set("chatgpt-account-id", tok.ProviderAccountID)
		}
		req.Header.Set("OpenAI-Beta", "responses=experimental")
		req.Header.Set("originator", "omp")
		req.Header.Set("version", codexClientVersion)
		req.Header.Set("Accept", "application/json")

		data, status, err := doJSON(ctx, client, req)
		if err != nil {
			lastErr = err
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, &protocol.ProviderError{Provider: VendorOpenAICodex, Status: status, Message: strings.TrimSpace(string(data))}
		}
		if status >= 400 {
			lastErr = &protocol.ProviderError{Provider: VendorOpenAICodex, Status: status, Message: strings.TrimSpace(string(data))}
			continue
		}
		models, err := parseCodexModels(data)
		if err != nil {
			lastErr = err
			continue
		}
		return models, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("list codex models: no endpoint answered")
	}
	return nil, lastErr
}

// parseCodexModels accepts both envelope shapes the backend has used:
// {models:[…]} and {data:[…]}, with the model id under slug or id.
func parseCodexModels(data []byte) ([]Model, error) {
	var decoded struct {
		Models []struct {
			Slug           string `json:"slug"`
			ID             string `json:"id"`
			ContextWindow  int    `json:"context_window"`
			ContextWindow2 int    `json:"contextWindow"`
		} `json:"models"`
		Data []struct {
			Slug           string `json:"slug"`
			ID             string `json:"id"`
			ContextWindow  int    `json:"context_window"`
			ContextWindow2 int    `json:"contextWindow"`
		} `json:"data"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("list codex models: decode: %w", err)
	}
	entries := decoded.Models
	if len(entries) == 0 {
		entries = decoded.Data
	}
	out := make([]Model, 0, len(entries))
	for _, m := range entries {
		id := m.Slug
		if id == "" {
			id = m.ID
		}
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, Model{ID: id, ContextWindow: firstPositive(m.ContextWindow, m.ContextWindow2)})
		}
	}
	return out, nil
}
