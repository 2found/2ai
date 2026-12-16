package oauth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/2found/2ai/feature/mcp/oauth"
)

func TestPKCEVectorFromRFC7636AppendixB(t *testing.T) {
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const want = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := oauth.Challenge(verifier); got != want {
		t.Fatalf("challenge = %s, want %s", got, want)
	}
	v1, err := oauth.NewVerifier()
	v2, _ := oauth.NewVerifier()
	if err != nil || len(v1) != 43 || v1 == v2 {
		t.Fatalf("verifiers %q %q %v", v1, v2, err)
	}
	if s, _ := oauth.NewState(); len(s) < 32 {
		t.Fatalf("state too short: %q", s)
	}
}

func TestParseChallenge(t *testing.T) {
	got := oauth.ParseChallenge(`Bearer realm="mcp", resource_metadata="https://x.example/.well-known/oauth-protected-resource/mcp", scope="a b", error="insufficient_scope", error_description="needs \"more\""`)
	want := oauth.BearerChallenge{ResourceMetadata: "https://x.example/.well-known/oauth-protected-resource/mcp", Scope: "a b", Error: "insufficient_scope", Description: `needs "more"`}
	if got != want {
		t.Fatalf("got %+v", got)
	}
	if c := oauth.ParseChallenge(`Basic realm="x"`); c != (oauth.BearerChallenge{}) {
		t.Fatalf("basic scheme parsed as %+v", c)
	}
	if c := oauth.ParseChallenge(`Bearer error=invalid_token`); c.Error != "invalid_token" {
		t.Fatalf("unquoted: %+v", c)
	}
	_ = oauth.ParseChallenge(`Bearer =,=="`) // malformed input must not panic or loop
}

// provider is one fixture authorization server plus the protected resource.
type provider struct {
	srv      *httptest.Server
	requests []string
	forms    []url.Values
	auth     []string
	rotate   bool
	failCode string
}

func newProvider(t *testing.T) *provider {
	p := &provider{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"resource": p.srv.URL + "/mcp", "authorization_servers": []string{p.srv.URL + "/as"}, "scopes_supported": []string{"mail.read"}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server/as", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.srv.URL + "/as", "authorization_endpoint": p.srv.URL + "/as/authorize", "token_endpoint": p.srv.URL + "/as/token",
			"registration_endpoint": p.srv.URL + "/as/register", "code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("/as/register", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		json.NewDecoder(r.Body).Decode(&req)
		req["client_id"] = "client-123"
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(req)
	})
	mux.HandleFunc("/as/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		p.forms = append(p.forms, r.PostForm)
		p.auth = append(p.auth, r.Header.Get("Authorization"))
		if p.failCode != "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"error": p.failCode, "error_description": "nope"})
			return
		}
		out := map[string]any{"access_token": "at-" + r.PostForm.Get("grant_type"), "token_type": "Bearer", "expires_in": 3600, "scope": "mail.read"}
		if r.PostForm.Get("grant_type") == "authorization_code" || p.rotate {
			out["refresh_token"] = "rt-new"
		}
		json.NewEncoder(w).Encode(out)
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

func TestDiscoveryDCRAuthorizeExchangeRefresh(t *testing.T) {
	p := newProvider(t)
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	c := &oauth.Client{HTTP: p.srv.Client(), Now: func() time.Time { return fixedNow }}

	res, err := c.DiscoverProtectedResource(ctx, p.srv.URL+"/mcp", "")
	if err != nil || res.AuthorizationServers[0] != p.srv.URL+"/as" || res.ScopesSupported[0] != "mail.read" {
		t.Fatalf("resource: %+v %v", res, err)
	}
	// An explicit metadata URL from WWW-Authenticate is used as is.
	if _, err := c.DiscoverProtectedResource(ctx, p.srv.URL+"/mcp", p.srv.URL+"/.well-known/oauth-protected-resource/mcp"); err != nil {
		t.Fatal(err)
	}
	meta, err := c.DiscoverAuthorizationServer(ctx, res.AuthorizationServers[0])
	if err != nil || !meta.SupportsS256() || meta.RegistrationEndpoint == "" {
		t.Fatalf("as meta: %+v %v", meta, err)
	}

	reg, err := c.Register(ctx, meta.RegistrationEndpoint, oauth.RegistrationRequest{RedirectURIs: []string{"https://app.example/cb"}, ClientName: "Soot"})
	if err != nil || reg.ClientID != "client-123" || reg.TokenEndpointAuthMethod != "none" || reg.GrantTypes[1] != "refresh_token" {
		t.Fatalf("registration: %+v %v", reg, err)
	}
	if _, err := c.Register(ctx, meta.RegistrationEndpoint, oauth.RegistrationRequest{}); err == nil {
		t.Fatal("registration without redirect URI accepted")
	}

	verifier, _ := oauth.NewVerifier()
	state, _ := oauth.NewState()
	authURL, err := oauth.BuildAuthorizeURL(oauth.AuthorizeParams{Endpoint: meta.AuthorizationEndpoint, ClientID: reg.ClientID, RedirectURI: "https://app.example/cb", Scope: "mail.read", State: state, CodeChallenge: oauth.Challenge(verifier), Resource: p.srv.URL + "/mcp"})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(authURL)
	q := u.Query()
	for k, want := range map[string]string{"response_type": "code", "client_id": "client-123", "code_challenge_method": "S256", "code_challenge": oauth.Challenge(verifier), "state": state, "resource": p.srv.URL + "/mcp", "scope": "mail.read", "redirect_uri": "https://app.example/cb"} {
		if q.Get(k) != want {
			t.Errorf("authorize %s = %q, want %q", k, q.Get(k), want)
		}
	}
	if !strings.HasPrefix(authURL, meta.AuthorizationEndpoint+"?") {
		t.Errorf("authorize URL %s", authURL)
	}

	tok, err := c.ExchangeCode(ctx, oauth.ExchangeParams{TokenEndpoint: meta.TokenEndpoint, ClientAuth: oauth.ClientAuth{ClientID: reg.ClientID}, Code: "the-code", RedirectURI: "https://app.example/cb", Verifier: verifier, Resource: p.srv.URL + "/mcp"})
	if err != nil || tok.AccessToken != "at-authorization_code" || tok.RefreshToken != "rt-new" || !tok.ExpiresAt.Equal(fixedNow.Add(time.Hour)) {
		t.Fatalf("exchange: %+v %v", tok, err)
	}
	f := p.forms[0]
	if f.Get("code") != "the-code" || f.Get("code_verifier") != verifier || f.Get("client_id") != "client-123" || f.Get("grant_type") != "authorization_code" || f.Get("resource") == "" {
		t.Errorf("exchange form %v", f)
	}
	if tok.Expired(fixedNow, time.Minute) || !tok.Expired(fixedNow.Add(time.Hour), 0) || !tok.Expired(fixedNow.Add(59*time.Minute+30*time.Second), time.Minute) {
		t.Error("Expired boundary wrong")
	}

	// Refresh without rotation keeps the old refresh token.
	next, err := c.Refresh(ctx, oauth.RefreshParams{TokenEndpoint: meta.TokenEndpoint, ClientAuth: oauth.ClientAuth{ClientID: "client-123"}, RefreshToken: "rt-old"})
	if err != nil || next.AccessToken != "at-refresh_token" || next.RefreshToken != "rt-old" {
		t.Fatalf("refresh: %+v %v", next, err)
	}
	p.rotate = true
	if next, _ = c.Refresh(ctx, oauth.RefreshParams{TokenEndpoint: meta.TokenEndpoint, ClientAuth: oauth.ClientAuth{ClientID: "client-123"}, RefreshToken: "rt-old"}); next.RefreshToken != "rt-new" {
		t.Errorf("rotated refresh token not returned: %+v", next)
	}
}

func TestConfidentialClientAuthModes(t *testing.T) {
	p := newProvider(t)
	c := &oauth.Client{HTTP: p.srv.Client()}
	ctx := context.Background()
	ep := p.srv.URL + "/as/token"
	if _, err := c.Refresh(ctx, oauth.RefreshParams{TokenEndpoint: ep, ClientAuth: oauth.ClientAuth{ClientID: "id", ClientSecret: "s3cret"}, RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	if p.forms[0].Get("client_secret") != "s3cret" || p.auth[0] != "" {
		t.Errorf("post mode: form=%v auth=%q", p.forms[0], p.auth[0])
	}
	if _, err := c.Refresh(ctx, oauth.RefreshParams{TokenEndpoint: ep, ClientAuth: oauth.ClientAuth{ClientID: "id", ClientSecret: "s3cret", Basic: true}, RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	if p.forms[1].Get("client_secret") != "" || !strings.HasPrefix(p.auth[1], "Basic ") {
		t.Errorf("basic mode: form=%v auth=%q", p.forms[1], p.auth[1])
	}
}

func TestErrorsAndRefusals(t *testing.T) {
	p := newProvider(t)
	c := &oauth.Client{HTTP: p.srv.Client()}
	ctx := context.Background()

	p.failCode = "invalid_grant"
	_, err := c.Refresh(ctx, oauth.RefreshParams{TokenEndpoint: p.srv.URL + "/as/token", ClientAuth: oauth.ClientAuth{ClientID: "id"}, RefreshToken: "dead"})
	if !oauth.IsInvalidGrant(err) {
		t.Fatalf("err = %v", err)
	}
	// Metadata for another resource or issuer is refused.
	if _, err := c.DiscoverProtectedResource(ctx, p.srv.URL+"/mcp", p.srv.URL+"/.well-known/oauth-authorization-server/as"); err == nil {
		t.Error("accepted a document that is not for this resource")
	}
	if _, err := c.DiscoverAuthorizationServer(ctx, p.srv.URL+"/other"); err == nil {
		t.Error("accepted metadata for a missing issuer")
	}
	// Missing pieces never build a URL.
	for _, bad := range []oauth.AuthorizeParams{
		{ClientID: "c", RedirectURI: "r", State: "s", CodeChallenge: "x"},
		{Endpoint: "https://a/b", ClientID: "c", RedirectURI: "r", CodeChallenge: "x"},
		{Endpoint: "https://a/b", ClientID: "c", RedirectURI: "r", State: "s"},
	} {
		if _, err := oauth.BuildAuthorizeURL(bad); err == nil {
			t.Errorf("built %+v", bad)
		}
	}
	// A response past the size bound is an error, not memory growth.
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"x":"` + strings.Repeat("a", 2<<20) + `"}`))
	}))
	defer big.Close()
	if _, err := c.DiscoverAuthorizationServer(ctx, big.URL); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("big response err = %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.Refresh(cctx, oauth.RefreshParams{TokenEndpoint: p.srv.URL + "/as/token", ClientAuth: oauth.ClientAuth{ClientID: "id"}, RefreshToken: "r"}); err == nil {
		t.Error("cancelled context ignored")
	}
}

// A header whose bytes change length when lower-cased (invalid UTF-8, U+023A)
// must not move the offset of "Bearer": a hostile server's 401 never panics.
func TestParseChallengeNeverPanicsOnOddBytes(t *testing.T) {
	for _, h := range []string{"\xffBearer", "ȺBearer", "ȺȺBearer scope=\"a\"", "\xff\xfe bearer error=invalid_token"} {
		got := oauth.ParseChallenge(h)
		if strings.Contains(h, "scope") && got.Scope != "a" {
			t.Fatalf("%q: scope = %q", h, got.Scope)
		}
		if strings.Contains(h, "invalid_token") && got.Error != "invalid_token" {
			t.Fatalf("%q: error = %q", h, got.Error)
		}
	}
}

// An http (not https, not loopback) endpoint is refused before any request:
// the authorize URL is never built and no token request is sent.
func TestInsecureEndpointsAreRefused(t *testing.T) {
	_, err := oauth.BuildAuthorizeURL(oauth.AuthorizeParams{Endpoint: "http://auth.example/authorize", ClientID: "c", RedirectURI: "http://127.0.0.1:1/cb", State: "s", CodeChallenge: "x"})
	if !errors.Is(err, oauth.ErrInsecureEndpoint) {
		t.Fatalf("authorize: err = %v", err)
	}
	c := &oauth.Client{}
	_, err = c.ExchangeCode(context.Background(), oauth.ExchangeParams{TokenEndpoint: "http://auth.example/token", ClientAuth: oauth.ClientAuth{ClientID: "c"}, Code: "k", Verifier: "v", RedirectURI: "http://127.0.0.1:1/cb"})
	if !errors.Is(err, oauth.ErrInsecureEndpoint) {
		t.Fatalf("token: err = %v", err)
	}
}
