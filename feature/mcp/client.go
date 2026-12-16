// Package mcp is a client for MCP servers over streamable HTTP (revision
// 2025-06-18; 2025-03-26 servers are accepted). It speaks initialize,
// tools/list, tools/call and ping, reads JSON or SSE responses, carries
// Mcp-Session-Id, notices notifications/tools/list_changed, caps what a tool
// result may weigh and turns a 401 into a typed *AuthError.
//
// The host owns everything else: the URL, the HTTP client (use one that guards
// private addresses), credentials (a TokenSource, plus static headers), token
// storage and the OAuth flow (see package oauth). stdio servers are not
// supported. Server-initiated requests other than ping are answered with
// "method not found", since the client declares no capabilities.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/2found/2ai/feature/mcp/oauth"
)

// TokenSource supplies the bearer token for each request. Token is called for
// every request, so an implementation caches and refreshes behind it. An error
// from Token fails the request without contacting the server.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Refresher is an optional TokenSource capability. After a 401 the client calls
// Refresh once and retries the request with the token it returns. A refresh
// failure surfaces as the original *AuthError.
type Refresher interface {
	Refresh(ctx context.Context) (string, error)
}

// Config configures a Client. URL is required.
type Config struct {
	// URL is the server's MCP endpoint.
	URL string
	// HTTPClient performs the requests. Nil means http.DefaultClient with no
	// overall timeout; per-request timeouts come from RequestTimeout.
	HTTPClient *http.Client
	// Token supplies a bearer token. Nil sends no Authorization header.
	Token TokenSource
	// Headers are added to every request (a host-injected API key header, for
	// example). They never come from model input.
	Headers map[string]string
	// ClientName and ClientVersion identify this client in initialize.
	ClientName, ClientVersion string
	// RequestTimeout bounds one request including its SSE stream. Zero means 60 s.
	RequestTimeout time.Duration
	// MaxResultBytes caps the text of one tool result. Zero means 256 KiB.
	MaxResultBytes int
	// MaxResponseBytes caps any one HTTP response body; past it the request
	// fails with ErrResponseTooLarge. Zero means 8 MiB.
	MaxResponseBytes int64
	// MaxTools bounds tools/list across pages. Zero means 1000.
	MaxTools int
}

// Client talks to one MCP server. It is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client
	next atomic.Int64

	initMu sync.Mutex // serializes initialize
	mu     sync.Mutex // guards the fields below
	ready  bool
	info   ServerInfo
	sessID string

	stale atomic.Bool
}

// New validates cfg and returns a Client. No request is made until first use.
func New(cfg Config) (*Client, error) {
	if !strings.HasPrefix(cfg.URL, "https://") && !strings.HasPrefix(cfg.URL, "http://") {
		return nil, fmt.Errorf("mcp: URL %q must be http or https", cfg.URL)
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "2ai"
	}
	if cfg.ClientVersion == "" {
		cfg.ClientVersion = "0"
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = 60 * time.Second
	}
	if cfg.MaxResultBytes <= 0 {
		cfg.MaxResultBytes = 256 << 10
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = 8 << 20
	}
	if cfg.MaxTools <= 0 {
		cfg.MaxTools = 1000
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = http.DefaultClient
	}
	return &Client{cfg: cfg, http: hc}, nil
}

// Initialize performs the handshake. It is idempotent and every other method
// calls it when needed, so hosts call it only to learn ServerInfo early.
func (c *Client) Initialize(ctx context.Context) (ServerInfo, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	c.mu.Lock()
	if c.ready {
		info := c.info
		c.mu.Unlock()
		return info, nil
	}
	c.mu.Unlock()
	return c.initialize(ctx)
}

func (c *Client) initialize(ctx context.Context) (ServerInfo, error) {
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": c.cfg.ClientName, "version": c.cfg.ClientVersion},
	}
	raw, err := c.request(ctx, "initialize", params)
	if err != nil {
		return ServerInfo{}, err
	}
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return ServerInfo{}, fmt.Errorf("mcp: decode initialize result: %w", err)
	}
	if !contains(supportedVersions, res.ProtocolVersion) {
		return ServerInfo{}, fmt.Errorf("mcp: server speaks protocol %q; this client supports %s", res.ProtocolVersion, strings.Join(supportedVersions, ", "))
	}
	info := ServerInfo{ProtocolVersion: res.ProtocolVersion, Name: res.ServerInfo.Name, Version: res.ServerInfo.Version, Instructions: res.Instructions}
	if res.Capabilities.Tools != nil {
		info.ListChanged = res.Capabilities.Tools.ListChanged
	}
	c.mu.Lock()
	c.info, c.ready = info, true
	c.mu.Unlock()
	if err := c.notify(ctx, "notifications/initialized", nil); err != nil {
		c.reset()
		return ServerInfo{}, err
	}
	return info, nil
}

func (c *Client) reset() {
	c.mu.Lock()
	c.ready, c.sessID = false, ""
	c.mu.Unlock()
}

// SessionID is the current Mcp-Session-Id, or "" when the server keeps none.
func (c *Client) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessID
}

// Stale reports that the server announced a tool-list change since the last
// ListTools. The caller decides when to refresh.
func (c *Client) Stale() bool { return c.stale.Load() }

// ListTools returns every tool, following pagination, and clears Stale.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	if _, err := c.Initialize(ctx); err != nil {
		return nil, err
	}
	// A change announced while we list must survive: clear first, list after.
	c.stale.Store(false)
	var tools []Tool
	cursor := ""
	for page := 0; page < 100; page++ {
		var params any
		if cursor != "" {
			params = map[string]any{"cursor": cursor}
		}
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			c.stale.Store(true)
			return nil, err
		}
		var res struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			c.stale.Store(true)
			return nil, fmt.Errorf("mcp: decode tools/list: %w", err)
		}
		tools = append(tools, res.Tools...)
		if len(tools) > c.cfg.MaxTools {
			c.stale.Store(true)
			return nil, fmt.Errorf("mcp: server lists more than %d tools", c.cfg.MaxTools)
		}
		if res.NextCursor == "" {
			return tools, nil
		}
		cursor = res.NextCursor
	}
	c.stale.Store(true)
	return nil, errors.New("mcp: tools/list has more than 100 pages")
}

// CallTool runs one tool. args is a JSON object (nil means none). A tool-level
// failure comes back as a result with IsError set; protocol, transport and
// authorization failures come back as errors.
func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (*CallResult, error) {
	if _, err := c.Initialize(ctx); err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return nil, err
	}
	var res wireResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("mcp: decode tools/call: %w", err)
	}
	return res.reduce(c.cfg.MaxResultBytes), nil
}

// Ping checks the server is answering.
func (c *Client) Ping(ctx context.Context) error {
	if _, err := c.Initialize(ctx); err != nil {
		return err
	}
	_, err := c.call(ctx, "ping", nil)
	return err
}

// Close ends the session (DELETE with the session id, which servers may refuse)
// and forgets it. A later call initializes again.
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	sess := c.sessID
	c.ready, c.sessID = false, ""
	c.mu.Unlock()
	if sess == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.cfg.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Mcp-Session-Id", sess)
	if err := c.decorate(ctx, req, ""); err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// Listen opens the server-to-client stream (HTTP GET) and handles what it
// carries (list_changed, ping) until it ends or ctx is cancelled. It returns
// ErrListenUnsupported when the server answers 405, nil when the stream ends
// normally. Hosts that want live staleness run it in a goroutine and reconnect.
func (c *Client) Listen(ctx context.Context) error {
	if _, err := c.Initialize(ctx); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if err := c.decorate(ctx, req, c.SessionID()); err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("mcp: server unreachable: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusMethodNotAllowed:
		return ErrListenUnsupported
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return authError(resp)
	case resp.StatusCode != http.StatusOK:
		return httpError(resp)
	}
	sse := newSSEReader(io.LimitReader(resp.Body, c.cfg.MaxResponseBytes))
	for {
		data, err := sse.next()
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return err
		}
		var msg rpcMessage
		if json.Unmarshal([]byte(data), &msg) == nil {
			c.handle(ctx, msg)
		}
	}
}

// --- JSON-RPC plumbing ------------------------------------------------------

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// call is request with session recovery: a 404 on a live session means the
// server dropped it, so initialize again and retry once.
func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := c.request(ctx, method, params)
	var he *HTTPError
	if errors.As(err, &he) && he.Status == http.StatusNotFound && c.SessionID() != "" {
		c.reset()
		if _, err := c.Initialize(ctx); err != nil {
			return nil, err
		}
		return c.request(ctx, method, params)
	}
	return raw, err
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.next.Add(1)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if params == nil {
		body, _ = json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method})
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	resp, err := c.post(ctx, body, method)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if method == "initialize" {
		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			c.mu.Lock()
			c.sessID = sid
			c.mu.Unlock()
		}
	}
	return c.readResponse(ctx, resp, fmt.Sprint(id))
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		m["params"] = params
	}
	body, _ := json.Marshal(m)
	ctx, cancel := context.WithTimeout(ctx, c.cfg.RequestTimeout)
	defer cancel()
	resp, err := c.post(ctx, body, method)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// post sends one message and returns the response if the status is a success.
// Failures are typed: *AuthError for 401/403, *HTTPError otherwise.
func (c *Client) post(ctx context.Context, body []byte, method string) (*http.Response, error) {
	retried := false
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		sess := ""
		if method != "initialize" {
			sess = c.SessionID()
		}
		if err := c.decorate(ctx, req, sess); err != nil {
			return nil, err
		}
		sentToken := req.Header.Get("Authorization") != ""
		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("mcp: server unreachable: %w", err)
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
			authErr := authError(resp)
			_ = resp.Body.Close()
			if r, ok := c.cfg.Token.(Refresher); ok && !retried && resp.StatusCode == http.StatusUnauthorized && sentToken {
				retried = true
				if _, rerr := r.Refresh(ctx); rerr == nil {
					continue
				}
			}
			return nil, authErr
		case resp.StatusCode < 200 || resp.StatusCode >= 300:
			err := httpError(resp)
			_ = resp.Body.Close()
			return nil, err
		}
		return resp, nil
	}
}

// decorate applies static headers, the negotiated version, the session and
// the bearer token.
func (c *Client) decorate(ctx context.Context, req *http.Request, sess string) error {
	for k, v := range c.cfg.Headers {
		req.Header.Set(k, v)
	}
	c.mu.Lock()
	version := c.info.ProtocolVersion
	c.mu.Unlock()
	if version != "" {
		req.Header.Set("MCP-Protocol-Version", version)
	}
	if sess != "" {
		req.Header.Set("Mcp-Session-Id", sess)
	}
	if c.cfg.Token != nil {
		token, err := c.cfg.Token.Token(ctx)
		if err != nil {
			return fmt.Errorf("mcp: token source: %w", err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return nil
}

func authError(resp *http.Response) *AuthError {
	h := resp.Header.Get("WWW-Authenticate")
	return &AuthError{Status: resp.StatusCode, WWWAuthenticate: h, Challenge: oauth.ParseChallenge(h)}
}

func httpError(resp *http.Response) *HTTPError {
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return &HTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(snippet))}
}

// readResponse finds the JSON-RPC response for id in a JSON or SSE body,
// handling the notifications and server requests that arrive before it.
func (c *Client) readResponse(ctx context.Context, resp *http.Response, id string) (json.RawMessage, error) {
	body := &capReader{r: resp.Body, left: c.cfg.MaxResponseBytes}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var messages func(yield func(rpcMessage) bool) error
	switch mt {
	case "application/json":
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, c.readErr(ctx, body, err)
		}
		messages = func(yield func(rpcMessage) bool) error {
			var batch []rpcMessage
			if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && trimmed[0] == '[' {
				if err := json.Unmarshal(trimmed, &batch); err != nil {
					return fmt.Errorf("mcp: decode response: %w", err)
				}
			} else {
				var one rpcMessage
				if err := json.Unmarshal(data, &one); err != nil {
					return fmt.Errorf("mcp: decode response: %w", err)
				}
				batch = []rpcMessage{one}
			}
			for _, m := range batch {
				if !yield(m) {
					return nil
				}
			}
			return nil
		}
	case "text/event-stream":
		sse := newSSEReader(body)
		messages = func(yield func(rpcMessage) bool) error {
			for {
				data, err := sse.next()
				if err != nil {
					if errors.Is(err, io.EOF) {
						return nil
					}
					return c.readErr(ctx, body, err)
				}
				var m rpcMessage
				if json.Unmarshal([]byte(data), &m) != nil {
					continue // not JSON-RPC; ignore like an unknown event
				}
				if !yield(m) {
					return nil
				}
			}
		}
	default:
		return nil, fmt.Errorf("mcp: unexpected response content type %q", resp.Header.Get("Content-Type"))
	}
	var result json.RawMessage
	var rpcErr *RPCError
	found := false
	err := messages(func(m rpcMessage) bool {
		if m.Method != "" {
			c.handle(ctx, m)
			return true
		}
		if string(bytes.Trim(m.ID, `"`)) != id {
			return true
		}
		result, rpcErr, found = m.Result, m.Error, true
		return false
	})
	if err != nil {
		return nil, err
	}
	if !found {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("mcp: response ended without a result")
	}
	if rpcErr != nil {
		return nil, rpcErr
	}
	return result, nil
}

func (c *Client) readErr(ctx context.Context, body *capReader, err error) error {
	switch {
	case body.exceeded:
		return ErrResponseTooLarge
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return fmt.Errorf("mcp: read response: %w", err)
}

// handle processes a server-initiated message seen inside a response stream.
func (c *Client) handle(ctx context.Context, m rpcMessage) {
	switch {
	case m.Method == "notifications/tools/list_changed":
		c.stale.Store(true)
	case len(m.ID) > 0 && m.Method != "":
		reply := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID)}
		if m.Method == "ping" {
			reply["result"] = map[string]any{}
		} else {
			reply["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		body, _ := json.Marshal(reply)
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if resp, err := c.post(cctx, body, "reply"); err == nil {
			_ = resp.Body.Close()
		}
	}
}

// capReader fails a read once more than left bytes have been delivered.
type capReader struct {
	r        io.Reader
	left     int64
	exceeded bool
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		// Distinguish a body of exactly the cap from one that goes past it.
		var one [1]byte
		if n, _ := c.r.Read(one[:]); n > 0 {
			c.exceeded = true
			return 0, ErrResponseTooLarge
		}
		return 0, io.EOF
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	return n, err
}

func contains(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
