package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/2found/2ai/core/ai/protocol"
)

const (
	// Antigravity's Cloud Code Assist endpoints: the daily host first, the
	// sandbox as failover. A transport failure or 5xx before the first stream
	// event retries on the next endpoint; once events flow the endpoint is
	// committed.
	antigravityDailyEndpoint   = "https://daily-cloudcode-pa.googleapis.com"
	antigravitySandboxEndpoint = "https://daily-cloudcode-pa.sandbox.googleapis.com"
	// AntigravityUserAgent mirrors the real antigravity/hub client; the backend
	// gates model availability on the version it carries. Exported because the
	// OAuth login path (internal/oauth) must present the same fingerprint — a
	// version bump in one place only would desynchronize login from chat.
	AntigravityUserAgent = "antigravity/hub/2.8.0 (aidev_client; os_type=darwin; arch=arm64; cl=963137146)"
)

// agThinkingConfig is the Cloud Code Assist generationConfig.thinkingConfig.
type agThinkingConfig struct {
	IncludeThoughts bool   `json:"includeThoughts"`
	ThinkingBudget  int    `json:"thinkingBudget,omitempty"`
	ThinkingLevel   string `json:"thinkingLevel,omitempty"`
}

var antigravityThinkingBudgets = map[string]int{
	"minimal": 1024,
	"low":     4096,
	"medium":  8192,
	"high":    16384,
	"xhigh":   24575,
	"max":     32768,
}

// antigravityThinking maps an effort onto the thinking config: a level for
// Gemini 3, otherwise a token budget, returned too so the caller can add it to
// the output ceiling. Off (or no effort) sends no config.
func antigravityThinking(model, effort string) (*agThinkingConfig, int) {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" || effort == "none" || effort == "off" {
		return nil, 0
	}
	config := &agThinkingConfig{IncludeThoughts: true}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gemini-3") {
		switch effort {
		case "minimal":
			config.ThinkingLevel = "MINIMAL"
		case "low":
			config.ThinkingLevel = "LOW"
		case "medium":
			config.ThinkingLevel = "MEDIUM"
		case "high", "xhigh", "max":
			config.ThinkingLevel = "HIGH"
		}
		return config, 0
	}
	config.ThinkingBudget = antigravityThinkingBudgets[effort]
	return config, config.ThinkingBudget
}

// antigravityEndpoints resolves the failover list: an explicit base URL pins
// one endpoint, otherwise daily then sandbox.
func antigravityEndpoints(baseURL string) []string {
	if base := strings.TrimRight(strings.TrimSpace(baseURL), "/"); base != "" {
		return []string{base}
	}
	return []string{antigravityDailyEndpoint, antigravitySandboxEndpoint}
}

// listAntigravityModels calls POST {endpoint}/v1internal:fetchAvailableModels
// with the account's project, trying the same endpoint failover as a chat
// request. The payload's models field has been observed both as a map keyed by
// model id and as a list of {name|model|id} entries; both parse.
func listAntigravityModels(ctx context.Context, client HTTPDoer, baseURL string, tok OAuthToken) ([]Model, error) {
	if client == nil {
		client = defaultHTTP()
	}
	body, err := json.Marshal(map[string]string{"project": tok.ProjectID})
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, endpoint := range antigravityEndpoints(baseURL) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			endpoint+"/v1internal:fetchAvailableModels", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", AntigravityUserAgent)

		data, status, err := doJSON(ctx, client, req)
		if err != nil {
			lastErr = err
			continue
		}
		if status >= 400 {
			lastErr = &protocol.ProviderError{Provider: VendorGoogleAntigravity, Status: status, Message: strings.TrimSpace(string(data))}
			continue
		}
		models, err := parseAntigravityModels(data)
		if err != nil {
			lastErr = err
			continue
		}
		return models, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("list antigravity models: no endpoint answered")
	}
	return nil, lastErr
}

// parseAntigravityModels accepts the fetchAvailableModels payload in both
// observed shapes: models as a map keyed by model id (each entry carrying
// displayName/maxTokens), or models as a list whose entries name the model
// under name, model, or id.
func parseAntigravityModels(data []byte) ([]Model, error) {
	var raw struct {
		Models json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("list antigravity models: decode: %w", err)
	}
	if len(raw.Models) == 0 {
		return nil, fmt.Errorf("list antigravity models: no models in response")
	}

	// Map form: {"models": {"<id>": {displayName, maxTokens, ...}}}.
	var asMap map[string]struct {
		Model          string `json:"model"`
		MaxTokens      int    `json:"maxTokens"`
		ContextWindow  int    `json:"context_window"`
		ContextWindow2 int    `json:"contextWindow"`
	}
	if err := json.Unmarshal(raw.Models, &asMap); err == nil && asMap != nil {
		out := make([]Model, 0, len(asMap))
		for id, m := range asMap {
			if mid := strings.TrimSpace(m.Model); mid != "" {
				id = mid
			}
			if id = strings.TrimSpace(id); id != "" {
				out = append(out, Model{ID: id, ContextWindow: firstPositive(m.MaxTokens, m.ContextWindow, m.ContextWindow2)})
			}
		}
		return out, nil
	}

	// List form: {"models": [{"name": "models/<id>" | "<id>", ...}]}.
	var asList []struct {
		Name           string `json:"name"`
		Model          string `json:"model"`
		ID             string `json:"id"`
		MaxTokens      int    `json:"maxTokens"`
		ContextWindow  int    `json:"context_window"`
		ContextWindow2 int    `json:"contextWindow"`
	}
	if err := json.Unmarshal(raw.Models, &asList); err != nil {
		return nil, fmt.Errorf("list antigravity models: decode models: %w", err)
	}
	out := make([]Model, 0, len(asList))
	for _, m := range asList {
		id := m.Model
		if id == "" {
			id = m.ID
		}
		if id == "" {
			id = m.Name
		}
		id = strings.TrimPrefix(strings.TrimSpace(id), "models/")
		if id != "" {
			out = append(out, Model{ID: id, ContextWindow: firstPositive(m.MaxTokens, m.ContextWindow, m.ContextWindow2)})
		}
	}
	return out, nil
}
