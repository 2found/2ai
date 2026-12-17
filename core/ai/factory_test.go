package ai

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/2found/2ai/core/ai/protocol"
)

func asLister(t *testing.T, provider ModelLister) *lister {
	t.Helper()
	l, ok := provider.(*lister)
	if !ok {
		t.Fatalf("New returned %T, want *lister", provider)
	}
	return l
}

// Identity resolution has to be right: an empty ID or Name falls back to the
// normalized vendor, and aliases collapse before anything downstream sees them.
func TestNew_ResolvesIdentityFromSpec(t *testing.T) {
	cases := []struct {
		name                  string
		spec                  Spec
		wantID, wantVendor    string
		wantName, wantBaseURL string
	}{
		{
			name:   "empty id and name fall back to the vendor",
			spec:   Spec{Vendor: "openai"},
			wantID: "openai", wantVendor: "openai", wantName: "openai", wantBaseURL: "",
		},
		{
			name:   "gemini is an alias for google",
			spec:   Spec{Vendor: "gemini", ID: "row-7", Name: "My Gemini"},
			wantID: "row-7", wantVendor: "google", wantName: "My Gemini", wantBaseURL: "",
		},
		{
			name:   "responses alias selects the public responses wire",
			spec:   Spec{Vendor: "responses"},
			wantID: VendorOpenAIResponses, wantVendor: VendorOpenAIResponses,
			wantName: VendorOpenAIResponses, wantBaseURL: "",
		},
		{
			name:   "base URL is trimmed of its trailing slash",
			spec:   Spec{Vendor: "anthropic", BaseURL: "https://gw.example/  "},
			wantID: "anthropic", wantVendor: "anthropic", wantName: "anthropic",
			wantBaseURL: "https://gw.example",
		},
		{
			name:   "an unknown vendor stays itself once it has a base URL",
			spec:   Spec{Vendor: "9router", BaseURL: "https://9router.example/v1"},
			wantID: "9router", wantVendor: "9router", wantName: "9router",
			wantBaseURL: "https://9router.example/v1",
		},
		{
			name:   "a known gateway gets its default base URL",
			spec:   Spec{Vendor: "deepseek"},
			wantID: "deepseek", wantVendor: "deepseek", wantName: "deepseek",
			wantBaseURL: ProviderDefaultURL("deepseek"),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := New(c.spec)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			l := asLister(t, p)
			if l.id != c.wantID || l.vendor != c.wantVendor || l.name != c.wantName || l.baseURL != c.wantBaseURL {
				t.Fatalf("id=%q vendor=%q name=%q base=%q; want %q/%q/%q/%q",
					l.id, l.vendor, l.name, l.baseURL, c.wantID, c.wantVendor, c.wantName, c.wantBaseURL)
			}
		})
	}
}

// An unknown vendor with no base URL has nowhere to send its traffic, and an
// OAuth vendor without an account pool has no credential: both fail at
// construction, which a host reads as "this provider cannot list".
func TestNew_RefusesWhatCannotList(t *testing.T) {
	_, err := New(Spec{Vendor: "mystery-gateway"})
	if err == nil || !strings.Contains(err.Error(), "base URL") {
		t.Fatalf("unknown vendor without a base URL: err = %v, want it to name the missing base URL", err)
	}
	for _, vendor := range []string{VendorClaudeCode, VendorOpenAICodex, VendorGoogleAntigravity, VendorDevin, VendorXaiOAuth, "codex"} {
		if _, err := New(Spec{Vendor: vendor}); err == nil || !strings.Contains(err.Error(), "TokenSource") {
			t.Fatalf("%s without a pool: err = %v, want TokenSource error", vendor, err)
		}
	}
}

// With no explicit base URL each vendor must fall back to its own default;
// sharing one fallback would send Anthropic traffic to OpenAI's host.
func TestNew_EffectiveBaseURLPerVendor(t *testing.T) {
	want := map[string]string{
		"openai":              defaultOpenAIBaseURL,
		VendorOpenAIResponses: defaultOpenAIBaseURL,
		"anthropic":           defaultAnthropicBaseURL,
		"google":              defaultGoogleBaseURL,
	}
	for vendor, url := range want {
		p, err := New(Spec{Vendor: vendor})
		if err != nil {
			t.Fatalf("New(%s): %v", vendor, err)
		}
		if got := asLister(t, p).effectiveBaseURL(); got != url {
			t.Fatalf("%s effective base = %q, want %q", vendor, got, url)
		}
	}
	// An explicit base URL always wins over the vendor default.
	p, _ := New(Spec{Vendor: "openai", BaseURL: "https://gw.example/v1"})
	if got := asLister(t, p).effectiveBaseURL(); got != "https://gw.example/v1" {
		t.Fatalf("explicit base URL was ignored: %q", got)
	}
}

// ListModels stamps provider identity onto every model so a collection can route
// a model id back to its owner. An unstamped row is unroutable.
func TestListModelsStampsProviderIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("Authorization = %q, want the spec's key", got)
		}
		w.Write([]byte(`{"data":[{"id":"gpt-5"},{"id":"gpt-5-mini"}]}`))
	}))
	defer srv.Close()

	p, err := New(Spec{ID: "row-1", Vendor: "openai", Name: "House GW",
		APIKey: "sk-test", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	models, err := p.ListModels(context.Background())
	if err != nil {
		t.Fatalf("ListModels: %v", err)
	}
	if len(models) != 2 {
		t.Fatalf("got %d models, want 2", len(models))
	}
	m := models[0]
	if m.ProviderID != "row-1" || m.ProviderVendor != "openai" ||
		m.ProviderName != "House GW" || m.ID != "gpt-5" {
		t.Fatalf("model = %+v, want it stamped with the provider identity", m)
	}
}

// A Chat Completions vendor's Compat decides whether its models take tools;
// the other wires always carry them.
func TestListModelsToolsFollowTheVendorsCompat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Write([]byte(`{"data":[{"id":"claude-x"}]}`))
			return
		}
		w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer srv.Close()
	noTools := Compat{MaxTokensField: "max_tokens"}
	for _, tc := range []struct {
		vendor string
		compat Compat
		want   protocol.CapabilitySupport
	}{
		{"openai", noTools, protocol.CapabilityUnsupported},
		{"openai", Compat{}, protocol.CapabilitySupported},
		{"9router", noTools, protocol.CapabilityUnsupported},
		{"deepseek", DefaultCompat(), protocol.CapabilitySupported},
		{VendorOpenAIResponses, noTools, protocol.CapabilitySupported},
		{"anthropic", noTools, protocol.CapabilitySupported},
	} {
		p, err := New(Spec{Vendor: tc.vendor, BaseURL: srv.URL, HTTP: srv.Client(), Compat: tc.compat})
		if err != nil {
			t.Fatalf("New(%s): %v", tc.vendor, err)
		}
		models, err := p.ListModels(context.Background())
		if err != nil || len(models) != 1 {
			t.Fatalf("%s: models=%+v err=%v", tc.vendor, models, err)
		}
		if got := models[0].Capabilities.Tools; got != tc.want {
			t.Fatalf("%s %+v: tools = %q, want %q", tc.vendor, tc.compat, got, tc.want)
		}
	}
}

// Each OAuth vendor lists through its own endpoint with a token drawn from the
// account pool, and reports the outcome back so a dead account rotates out.
func TestListModelsOAuthVendorsUseThePool(t *testing.T) {
	for _, tc := range []struct {
		vendor, method, path, body, want string
	}{
		{VendorClaudeCode, http.MethodGet, "/v1/models", `{"data":[{"id":"claude-opus-4-8"}]}`, "claude-opus-4-8"},
		{VendorOpenAICodex, http.MethodGet, "/codex/models", `{"models":[{"slug":"gpt-5.5","context_window":272000}]}`, "gpt-5.5"},
		{VendorGoogleAntigravity, http.MethodPost, "/v1internal:fetchAvailableModels", `{"models":{"gemini-3-pro":{"maxTokens":1048576}}}`, "gemini-3-pro"},
		{VendorXaiOAuth, http.MethodGet, "/models", `{"data":[{"id":"grok-5"}]}`, "grok-5"},
	} {
		t.Run(tc.vendor, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path {
					http.NotFound(w, r)
					return
				}
				if got := r.Header.Get("Authorization"); got != "Bearer pooled" {
					t.Errorf("Authorization = %q, want the pooled token", got)
				}
				w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			pool := &fakeTokenSource{tokens: []OAuthToken{{AccountID: "a", AccessToken: "pooled", ProjectID: "p"}}}
			p, err := New(Spec{ID: "row", Vendor: tc.vendor, BaseURL: srv.URL, HTTP: srv.Client(), TokenSource: pool})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			models, err := p.ListModels(context.Background())
			if err != nil || len(models) != 1 || models[0].ID != tc.want || models[0].ProviderVendor != tc.vendor {
				t.Fatalf("models=%+v err=%v, want %s", models, err, tc.want)
			}
			if models[0].Capabilities.Tools != protocol.CapabilitySupported {
				t.Fatalf("tools = %q, want supported", models[0].Capabilities.Tools)
			}
			if pool.acquireN != 1 || len(pool.reports) != 1 || pool.reports[0].err != nil {
				t.Fatalf("pool acquire=%d reports=%+v, want one clean report", pool.acquireN, pool.reports)
			}
		})
	}
}

// A refused list call reports its error to the pool; an empty pool surfaces as
// a provider error without a request.
func TestListModelsOAuthFailuresReachThePool(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "revoked", http.StatusUnauthorized)
	}))
	defer srv.Close()
	pool := &fakeTokenSource{tokens: []OAuthToken{{AccountID: "a", AccessToken: "dead"}}}
	p, err := New(Spec{Vendor: VendorOpenAICodex, BaseURL: srv.URL, HTTP: srv.Client(), TokenSource: pool})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.ListModels(context.Background())
	var providerErr *protocol.ProviderError
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusUnauthorized {
		t.Fatalf("err = %v, want 401 provider error", err)
	}
	if len(pool.reports) != 1 || pool.reports[0].err == nil {
		t.Fatalf("reports = %+v, want the failure reported", pool.reports)
	}

	empty := &fakeTokenSource{acquireEr: errors.New("no usable account")}
	p, _ = New(Spec{Vendor: VendorClaudeCode, TokenSource: empty})
	if _, err := p.ListModels(context.Background()); !errors.As(err, &providerErr) || !strings.Contains(err.Error(), "no usable account") {
		t.Fatalf("empty pool err = %v, want provider error", err)
	}
}
