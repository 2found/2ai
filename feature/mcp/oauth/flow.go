package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// RegistrationRequest is an RFC 7591 client metadata document.
type RegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// Registration is the server's answer: the credentials the host must store.
type Registration struct {
	ClientID              string `json:"client_id"`
	ClientSecret          string `json:"client_secret,omitempty"`
	ClientIDIssuedAt      int64  `json:"client_id_issued_at,omitempty"`
	ClientSecretExpiresAt int64  `json:"client_secret_expires_at,omitempty"`
	RegistrationRequest
}

// Register performs dynamic client registration. A public client sends
// TokenEndpointAuthMethod "none"; the defaults below describe one.
func (c *Client) Register(ctx context.Context, endpoint string, req RegistrationRequest) (*Registration, error) {
	if len(req.RedirectURIs) == 0 {
		return nil, errors.New("oauth: registration needs at least one redirect URI")
	}
	if req.GrantTypes == nil {
		req.GrantTypes = []string{"authorization_code", "refresh_token"}
	}
	if req.ResponseTypes == nil {
		req.ResponseTypes = []string{"code"}
	}
	if req.TokenEndpointAuthMethod == "" {
		req.TokenEndpointAuthMethod = "none"
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json")
	var out Registration
	if err := c.do(hr, &out); err != nil {
		return nil, err
	}
	if out.ClientID == "" {
		return nil, errors.New("oauth: registration response has no client_id")
	}
	return &out, nil
}

// AuthorizeParams describe one authorization request.
type AuthorizeParams struct {
	Endpoint      string
	ClientID      string
	RedirectURI   string
	Scope         string // optional, space separated
	State         string // required: the host's anti-forgery value
	CodeChallenge string // from Challenge(verifier)
	Resource      string // the MCP server URL (RFC 8707), optional but recommended
}

// BuildAuthorizeURL returns the URL to send the user's browser to. The request
// always uses response_type=code and code_challenge_method=S256.
func BuildAuthorizeURL(p AuthorizeParams) (string, error) {
	switch {
	case p.Endpoint == "" || p.ClientID == "" || p.RedirectURI == "":
		return "", errors.New("oauth: authorize URL needs an endpoint, client id and redirect URI")
	case p.State == "":
		return "", errors.New("oauth: authorize URL needs a state")
	case p.CodeChallenge == "":
		return "", errors.New("oauth: authorize URL needs a PKCE code challenge")
	}
	u, err := url.Parse(p.Endpoint)
	if err != nil {
		return "", err
	}
	if err := secureEndpoint(u); err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.ClientID)
	q.Set("redirect_uri", p.RedirectURI)
	q.Set("state", p.State)
	q.Set("code_challenge", p.CodeChallenge)
	q.Set("code_challenge_method", "S256")
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	if p.Resource != "" {
		q.Set("resource", p.Resource)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Token is a token endpoint success. ExpiresAt is zero when the server gave no
// lifetime. The host stores it; this package does not.
type Token struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Scope        string    `json:"scope,omitempty"`
	ExpiresIn    int64     `json:"expires_in,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
}

// Expired reports whether the token is past (or within skew of) its expiry.
func (t Token) Expired(now time.Time, skew time.Duration) bool {
	return !t.ExpiresAt.IsZero() && !now.Add(skew).Before(t.ExpiresAt)
}

// ClientAuth identifies the client at the token endpoint.
type ClientAuth struct {
	ClientID     string
	ClientSecret string // empty for a public client
	// Basic sends the secret as HTTP Basic (client_secret_basic) instead of in
	// the form body (client_secret_post).
	Basic bool
}

// ExchangeParams redeem an authorization code.
type ExchangeParams struct {
	TokenEndpoint string
	ClientAuth
	Code        string
	RedirectURI string
	Verifier    string
	Resource    string
}

// ExchangeCode trades the code for tokens.
func (c *Client) ExchangeCode(ctx context.Context, p ExchangeParams) (*Token, error) {
	if p.Code == "" || p.Verifier == "" || p.RedirectURI == "" {
		return nil, errors.New("oauth: code exchange needs a code, redirect URI and verifier")
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {p.Code}, "redirect_uri": {p.RedirectURI}, "code_verifier": {p.Verifier}}
	if p.Resource != "" {
		form.Set("resource", p.Resource)
	}
	return c.token(ctx, p.TokenEndpoint, p.ClientAuth, form)
}

// RefreshParams redeem a refresh token.
type RefreshParams struct {
	TokenEndpoint string
	ClientAuth
	RefreshToken string
	Scope        string
	Resource     string
}

// Refresh trades a refresh token for a new access token. A server that rotates
// refresh tokens returns the new one in the result; a server that does not
// returns none, and the host keeps the old one (Token.RefreshToken is then
// carried over so callers can store the result unconditionally).
func (c *Client) Refresh(ctx context.Context, p RefreshParams) (*Token, error) {
	if p.RefreshToken == "" {
		return nil, errors.New("oauth: refresh needs a refresh token")
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {p.RefreshToken}}
	if p.Scope != "" {
		form.Set("scope", p.Scope)
	}
	if p.Resource != "" {
		form.Set("resource", p.Resource)
	}
	tok, err := c.token(ctx, p.TokenEndpoint, p.ClientAuth, form)
	if err != nil {
		return nil, err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = p.RefreshToken
	}
	return tok, nil
}

func (c *Client) token(ctx context.Context, endpoint string, auth ClientAuth, form url.Values) (*Token, error) {
	if endpoint == "" || auth.ClientID == "" {
		return nil, errors.New("oauth: token request needs an endpoint and client id")
	}
	if auth.ClientSecret == "" || !auth.Basic {
		form.Set("client_id", auth.ClientID)
	}
	if auth.ClientSecret != "" && !auth.Basic {
		form.Set("client_secret", auth.ClientSecret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if auth.ClientSecret != "" && auth.Basic {
		req.SetBasicAuth(url.QueryEscape(auth.ClientID), url.QueryEscape(auth.ClientSecret))
	}
	var tok Token
	if err := c.do(req, &tok); err != nil {
		return nil, err
	}
	if tok.AccessToken == "" {
		return nil, errors.New("oauth: token response has no access_token")
	}
	if tok.ExpiresIn > 0 {
		tok.ExpiresAt = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	return &tok, nil
}
