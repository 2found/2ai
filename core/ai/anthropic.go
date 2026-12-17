package ai

import (
	"context"
	"net/http"
)

const (
	defaultAnthropicBaseURL = "https://api.anthropic.com"
	anthropicVersion        = "2023-06-01"
	// claudeCodeUserAgent is the User-Agent the Claude Code CLI sends; the
	// OAuth surface expects the subscription client's fingerprint, not a
	// generic SDK one.
	claudeCodeUserAgent = "claude-cli/2.1.257 (external, cli)"
)

// listClaudeCodeModels calls GET {base}/v1/models with the OAuth account's
// Bearer credential — the same endpoint as listAnthropicModels, but the
// subscription surface authenticates with the token, not x-api-key.
func listClaudeCodeModels(ctx context.Context, client HTTPDoer, baseURL string, tok OAuthToken) ([]Model, error) {
	listed, err := listModelsV1(ctx, client, baseURL, func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
		req.Header.Set("User-Agent", claudeCodeUserAgent)
		req.Header.Set("x-app", "cli")
	})
	if err != nil {
		return nil, err
	}
	out := make([]Model, 0, len(listed))
	for _, m := range listed {
		out = append(out, Model{ID: m.ID, ContextWindow: m.ContextWindow})
	}
	return out, nil
}
