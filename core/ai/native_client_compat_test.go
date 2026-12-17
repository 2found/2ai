package ai

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestNativeClientDeveloperRoleOnlyForOpenAIAPI(t *testing.T) {
	for _, tc := range []struct {
		baseURL   string
		developer bool
	}{
		{"https://api.openai.com/v1", true},
		{"https://ai.example.com/v1", false},
		{"http://127.0.0.1:7812/v1", false},
	} {
		client, err := NewNativeClient(ClientSpec{Name: "openai", APIKey: "key", BaseURL: tc.baseURL})
		if err != nil {
			t.Fatal(err)
		}
		candidate, err := client.Candidate("m", 100000)
		if err != nil {
			t.Fatal(err)
		}
		compat, err := ResolveOpenAICompletionsCompat(candidate.Model)
		if err != nil {
			t.Fatal(err)
		}
		if compat.SupportsDeveloperRole != tc.developer {
			t.Fatalf("%s: supportsDeveloperRole=%v, want %v", tc.baseURL, compat.SupportsDeveloperRole, tc.developer)
		}
	}
}

// Each API-key vendor resolves to the wire, identity, endpoint and compat the
// native transports expect, without building any other client.
func TestNativeClientAPIKeyVendorDefaults(t *testing.T) {
	type model struct {
		Provider string         `json:"provider"`
		API      string         `json:"api"`
		BaseURL  string         `json:"baseUrl"`
		Compat   map[string]any `json:"compat"`
	}
	gateway := map[string]any{"maxTokensField": "max_tokens", "supportsDeveloperRole": false}
	for _, tc := range []struct {
		spec ClientSpec
		want model
	}{
		{ClientSpec{Name: ""}, model{"openai", "openai-completions", defaultOpenAIBaseURL, map[string]any{"maxTokensField": "max_tokens"}}},
		{ClientSpec{Name: "OpenAI", BaseURL: "https://api.openai.com/v1/", Compat: Compat{MaxTokensField: "max_completion_tokens"}}, model{"openai", "openai-completions", "https://api.openai.com/v1", map[string]any{"maxTokensField": "max_completion_tokens"}}},
		{ClientSpec{Name: "openai-responses", BaseURL: "https://gw.example/v1/responses"}, model{"openai-responses", "openai-responses", "https://gw.example/v1", nil}},
		{ClientSpec{Name: "anthropic"}, model{"anthropic", "anthropic-messages", defaultAnthropicBaseURL, nil}},
		{ClientSpec{Name: "anthropic", BaseURL: "https://gw.example/"}, model{"anthropic", "anthropic-messages", "https://gw.example", nil}},
		{ClientSpec{Name: "gemini", Compat: Compat{MaxTokensField: "max_completion_tokens"}}, model{"google", "openai-completions", defaultGeminiBaseURL, gateway}},
		{ClientSpec{Name: "google", BaseURL: " https://eu.example/v1/ "}, model{"google", "openai-completions", "https://eu.example/v1", gateway}},
		{ClientSpec{Name: "deepseek"}, model{"deepseek", "openai-completions", strings.TrimRight(ProviderDefaultURL("deepseek"), "/"), gateway}},
		{ClientSpec{Name: "opencode-go", BaseURL: "https://gw.example/v1"}, model{"opencode-go", "openai-completions", "https://gw.example/v1", gateway}},
		{ClientSpec{Name: "9Router", BaseURL: "https://9router.example/v1", Compat: DefaultCompat()}, model{"9router", "openai-completions", "https://9router.example/v1", gateway}},
		// A NormalizeVendor alias the native client does not fold is a gateway
		// of that name, as before.
		{ClientSpec{Name: "responses", BaseURL: "https://gw.example/v1", Compat: DefaultCompat()}, model{"responses", "openai-completions", "https://gw.example/v1", gateway}},
	} {
		client, err := NewNativeClient(tc.spec)
		if err != nil {
			t.Fatalf("%+v: %v", tc.spec, err)
		}
		candidate, err := client.Candidate("m", 1000)
		if err != nil {
			t.Fatal(err)
		}
		var got model
		if err := json.Unmarshal(candidate.Model, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%+v: model = %+v, want %+v", tc.spec, got, tc.want)
		}
	}
	for _, spec := range []ClientSpec{
		{Name: "mystery"}, // no base URL
		{Name: "mystery", BaseURL: "https://gw.example/v1"}, // no compat
		{Name: "anthropic", BaseURL: "ftp://gw.example"},
		{Name: "openai", BaseURL: "https://user:pass@gw.example/v1"},
		{Name: VendorClaudeCode}, // OAuth without a pool
	} {
		if _, err := NewNativeClient(spec); err == nil {
			t.Fatalf("%+v: constructed, want an error", spec)
		}
	}
}
