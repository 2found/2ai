// Package oauth holds the pure OAuth 2.1 pieces an MCP host drives to connect a
// user to a protected server: challenge parsing, protected-resource and
// authorization-server discovery (RFC 9728, RFC 8414), PKCE S256 (RFC 7636),
// dynamic client registration (RFC 7591), the authorize URL and the code and
// refresh exchanges (RFC 6749, resource indicators per RFC 8707).
//
// The package stores nothing and serves no redirect. The host owns the
// redirect endpoint, the state-to-verifier table and token storage; every call
// takes the HTTP client the host trusts (for example an SSRF-guarded one).
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// maxBody bounds every response this package reads.
const maxBody = 1 << 20

// Client carries the host's transport. The zero value is usable.
type Client struct {
	// HTTP performs every request. Nil means a client with a 30 s timeout.
	HTTP *http.Client
	// Now supplies the clock for token expiry. Nil means time.Now.
	Now func() time.Time
}

func (c *Client) http() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Error is an OAuth error response (RFC 6749 section 5.2) or a non-JSON failure.
type Error struct {
	Status      int
	Code        string // e.g. invalid_grant, invalid_client
	Description string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("oauth: HTTP %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Description != "" {
		msg += ": " + e.Description
	}
	return msg
}

// IsInvalidGrant reports that a refresh token or code is no longer usable and
// the user must authorize again.
func IsInvalidGrant(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == "invalid_grant"
}

// --- PKCE ------------------------------------------------------------------

// NewVerifier returns a code verifier: 32 random bytes, base64url, 43 characters.
func NewVerifier() (string, error) { return randomToken(32) }

// NewState returns an unguessable state value for the authorization request.
func NewState() (string, error) { return randomToken(24) }

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Challenge derives the S256 code challenge for a verifier (RFC 7636 section 4.2).
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// --- WWW-Authenticate ------------------------------------------------------

// BearerChallenge is what a 401 or 403 tells the client to do next.
type BearerChallenge struct {
	// ResourceMetadata is the protected-resource metadata URL (RFC 9728), if sent.
	ResourceMetadata string
	Scope            string
	Error            string // invalid_token, insufficient_scope, ...
	Description      string
}

// ParseChallenge reads the Bearer parameters from a WWW-Authenticate value.
// Unknown parameters and other schemes are ignored; a malformed value yields
// the fields recovered so far.
func ParseChallenge(header string) BearerChallenge {
	var out BearerChallenge
	h := strings.TrimSpace(header)
	i := indexFold(h, "bearer")
	if i < 0 {
		return out
	}
	h = h[i+len("bearer"):]
	for {
		h = strings.TrimLeft(h, " \t,")
		eq := strings.IndexByte(h, '=')
		if eq <= 0 || strings.ContainsAny(h[:eq], " \t") {
			return out
		}
		key := strings.ToLower(h[:eq])
		h = h[eq+1:]
		var val string
		if strings.HasPrefix(h, `"`) {
			var b strings.Builder
			j := 1
			for ; j < len(h) && h[j] != '"'; j++ {
				if h[j] == '\\' && j+1 < len(h) {
					j++
				}
				b.WriteByte(h[j])
			}
			val = b.String()
			if j < len(h) {
				j++
			}
			h = h[j:]
		} else {
			j := strings.IndexAny(h, ", \t")
			if j < 0 {
				j = len(h)
			}
			val, h = h[:j], h[j:]
		}
		switch key {
		case "resource_metadata":
			out.ResourceMetadata = val
		case "scope":
			out.Scope = val
		case "error":
			out.Error = val
		case "error_description":
			out.Description = val
		}
	}
}

// indexFold is the byte offset in s of the ASCII word sub (lower case),
// matched without regard to ASCII case. It scans s itself, so the offset is
// always one into s, whatever other bytes s holds.
func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}

// --- discovery -------------------------------------------------------------

// ProtectedResource is RFC 9728 metadata.
type ProtectedResource struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported,omitempty"`
	BearerMethodsSupported []string `json:"bearer_methods_supported,omitempty"`
}

// DiscoverProtectedResource fetches the metadata of an MCP server. metadataURL
// is the WWW-Authenticate resource_metadata value when the server sent one;
// otherwise the well-known URL is derived from resourceURL (RFC 9728 section 3).
// The returned resource must equal resourceURL, so a document served for
// another resource is refused.
func (c *Client) DiscoverProtectedResource(ctx context.Context, resourceURL, metadataURL string) (*ProtectedResource, error) {
	u, err := url.Parse(resourceURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("oauth: invalid resource URL %q", resourceURL)
	}
	candidates := []string{metadataURL}
	if metadataURL == "" {
		candidates = wellKnown(u, "oauth-protected-resource")
		// A root-path resource is also probed at the bare well-known URL.
	}
	var lastErr error
	for _, candidate := range candidates {
		var meta ProtectedResource
		if err := c.getJSON(ctx, candidate, &meta); err != nil {
			lastErr = err
			continue
		}
		if !sameResource(meta.Resource, resourceURL) {
			return nil, fmt.Errorf("oauth: protected resource metadata is for %q, not %q", meta.Resource, resourceURL)
		}
		if len(meta.AuthorizationServers) == 0 {
			return nil, errors.New("oauth: protected resource metadata lists no authorization server")
		}
		return &meta, nil
	}
	return nil, fmt.Errorf("oauth: discover protected resource: %w", lastErr)
}

// ServerMetadata is RFC 8414 authorization-server metadata (the subset a host needs).
type ServerMetadata struct {
	Issuer                        string   `json:"issuer"`
	AuthorizationEndpoint         string   `json:"authorization_endpoint"`
	TokenEndpoint                 string   `json:"token_endpoint"`
	RegistrationEndpoint          string   `json:"registration_endpoint,omitempty"`
	ScopesSupported               []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported        []string `json:"response_types_supported,omitempty"`
	GrantTypesSupported           []string `json:"grant_types_supported,omitempty"`
	CodeChallengeMethodsSupported []string `json:"code_challenge_methods_supported,omitempty"`
	TokenEndpointAuthMethods      []string `json:"token_endpoint_auth_methods_supported,omitempty"`
}

// SupportsS256 reports whether the server advertises PKCE S256. MCP clients
// must refuse a server that does not (it is the only method this package builds).
func (m *ServerMetadata) SupportsS256() bool {
	for _, v := range m.CodeChallengeMethodsSupported {
		if v == "S256" {
			return true
		}
	}
	return false
}

// DiscoverAuthorizationServer fetches the metadata for an issuer, trying RFC
// 8414 then OpenID Connect discovery. The returned issuer must equal the one
// asked for.
func (c *Client) DiscoverAuthorizationServer(ctx context.Context, issuer string) (*ServerMetadata, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("oauth: invalid issuer %q", issuer)
	}
	candidates := wellKnown(u, "oauth-authorization-server")
	candidates = append(candidates, wellKnown(u, "openid-configuration")...)
	if p := strings.TrimRight(u.Path, "/"); p != "" {
		candidates = append(candidates, strings.TrimRight(issuer, "/")+"/.well-known/openid-configuration")
	}
	var lastErr error
	for _, candidate := range candidates {
		var meta ServerMetadata
		if err := c.getJSON(ctx, candidate, &meta); err != nil {
			lastErr = err
			continue
		}
		if strings.TrimRight(meta.Issuer, "/") != strings.TrimRight(issuer, "/") {
			return nil, fmt.Errorf("oauth: authorization server metadata is for %q, not %q", meta.Issuer, issuer)
		}
		if meta.AuthorizationEndpoint == "" || meta.TokenEndpoint == "" {
			return nil, errors.New("oauth: authorization server metadata lacks an authorization or token endpoint")
		}
		return &meta, nil
	}
	return nil, fmt.Errorf("oauth: discover authorization server: %w", lastErr)
}

// wellKnown builds the RFC 8615 URLs for a resource or issuer: the suffix is
// inserted between host and path, and the bare form is the fallback.
func wellKnown(u *url.URL, suffix string) []string {
	base := u.Scheme + "://" + u.Host + "/.well-known/" + suffix
	path := strings.TrimRight(u.Path, "/")
	if path == "" {
		return []string{base}
	}
	return []string{base + path, base}
}

func sameResource(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

func (c *Client) getJSON(ctx context.Context, rawURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	return c.do(req, out)
}

// ErrInsecureEndpoint refuses an OAuth endpoint that is not https: codes,
// verifiers, refresh tokens and client secrets never travel in clear text.
// A loopback host (a local test server, a local app) is the one exception.
var ErrInsecureEndpoint = errors.New("oauth: endpoint must use https")

// secureEndpoint checks a discovered or configured endpoint URL.
func secureEndpoint(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s://%s", ErrInsecureEndpoint, u.Scheme, u.Host)
}

func (c *Client) do(req *http.Request, out any) error {
	if err := secureEndpoint(req.URL); err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxBody {
		return fmt.Errorf("oauth: response from %s exceeds %d bytes", req.URL.Host, maxBody)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode}
		var wire struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if json.Unmarshal(body, &wire) == nil {
			e.Code, e.Description = wire.Error, wire.Description
		}
		return e
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("oauth: decode response from %s: %w", req.URL.Host, err)
	}
	return nil
}
