package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/2found/2ai/feature/mcp"
)

func newClient(t *testing.T, f *fixture, mutate ...func(*mcp.Config)) *mcp.Client {
	t.Helper()
	cfg := mcp.Config{URL: f.URL(), RequestTimeout: 5 * time.Second}
	for _, m := range mutate {
		m(&cfg)
	}
	c, err := mcp.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type staticToken string

func (s staticToken) Token(context.Context) (string, error) { return string(s), nil }

func TestInitializeListCallJSONAndSSE(t *testing.T) {
	for _, sse := range []bool{false, true} {
		name := map[bool]string{false: "json", true: "sse"}[sse]
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.SSE = sse
			f.addTools(3)
			c := newClient(t, f)
			ctx := context.Background()
			info, err := c.Initialize(ctx)
			if err != nil || info.ProtocolVersion != "2025-06-18" || info.Name != "fixture" || !info.ListChanged || info.Instructions == "" {
				t.Fatalf("initialize: %+v %v", info, err)
			}
			if c.SessionID() != "sess-1" {
				t.Fatalf("session = %q", c.SessionID())
			}
			tools, err := c.ListTools(ctx)
			if err != nil || len(tools) != 3 || tools[1].Name != "tool_01" {
				t.Fatalf("list: %v %v", tools, err)
			}
			res, err := c.CallTool(ctx, "tool_01", json.RawMessage(`{"q":"x"}`))
			if err != nil || res.Text() != "ok:tool_01" || res.IsError || res.Truncated {
				t.Fatalf("call: %+v %v", res, err)
			}
			// Every request after initialize carries the session and negotiated version.
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, r := range f.Requests[1:] {
				if r.Session != "sess-1" || r.Version != "2025-06-18" {
					t.Errorf("%s sent session=%q version=%q", r.Method, r.Session, r.Version)
				}
			}
			if f.Requests[0].Method != "initialize" || f.Requests[1].Method != "notifications/initialized" {
				t.Errorf("handshake order: %v", f.Requests)
			}
		})
	}
}

func TestListToolsFollowsPagination(t *testing.T) {
	f := newFixture(t)
	f.addTools(7)
	f.PageSize = 3
	tools, err := newClient(t, f).ListTools(context.Background())
	if err != nil || len(tools) != 7 {
		t.Fatalf("got %d tools, %v", len(tools), err)
	}
	var lists int
	for _, m := range f.methods() {
		if m == "tools/list" {
			lists++
		}
	}
	if lists != 3 {
		t.Errorf("tools/list pages = %d, want 3", lists)
	}
}

func TestListToolsRefusesRunawayServer(t *testing.T) {
	f := newFixture(t)
	f.addTools(10)
	_, err := newClient(t, f, func(c *mcp.Config) { c.MaxTools = 5 }).ListTools(context.Background())
	if err == nil || !strings.Contains(err.Error(), "more than 5 tools") {
		t.Fatalf("err = %v", err)
	}
}

func TestOlderProtocolAcceptedUnknownRefused(t *testing.T) {
	f := newFixture(t)
	f.Version = "2025-03-26"
	c := newClient(t, f)
	if info, err := c.Initialize(context.Background()); err != nil || info.ProtocolVersion != "2025-03-26" {
		t.Fatalf("older version: %+v %v", info, err)
	}
	if _, err := c.ListTools(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	last := f.Requests[len(f.Requests)-1]
	f.mu.Unlock()
	if last.Version != "2025-03-26" {
		t.Errorf("header carries %q, want the negotiated version", last.Version)
	}

	g := newFixture(t)
	g.Version = "2024-11-05"
	if _, err := newClient(t, g).Initialize(context.Background()); err == nil || !strings.Contains(err.Error(), "2024-11-05") {
		t.Fatalf("legacy version err = %v", err)
	}
}

func TestUnauthorizedIsTypedWithChallenge(t *testing.T) {
	f := newFixture(t)
	f.Token = "good"
	c := newClient(t, f, func(c *mcp.Config) { c.Token = staticToken("stale") })
	_, err := c.ListTools(context.Background())
	var auth *mcp.AuthError
	if !errors.As(err, &auth) || !errors.Is(err, mcp.ErrUnauthorized) || auth.Status != 401 {
		t.Fatalf("err = %#v", err)
	}
	if auth.Challenge.ResourceMetadata != f.srv.URL+"/.well-known/oauth-protected-resource" || auth.Challenge.Scope != "mail.read" {
		t.Errorf("challenge = %+v", auth.Challenge)
	}
	// No token at all is the same typed error.
	if _, err := newClient(t, f).ListTools(context.Background()); !errors.Is(err, mcp.ErrUnauthorized) {
		t.Fatalf("no token: %v", err)
	}
}

type refreshing struct {
	tok     string
	refresh int
}

func (r *refreshing) Token(context.Context) (string, error) { return r.tok, nil }
func (r *refreshing) Refresh(context.Context) (string, error) {
	r.refresh++
	r.tok = "good"
	return r.tok, nil
}

func TestRefresherRetriesOnce(t *testing.T) {
	f := newFixture(t)
	f.Token = "good"
	src := &refreshing{tok: "expired"}
	c := newClient(t, f, func(c *mcp.Config) { c.Token = src })
	if _, err := c.ListTools(context.Background()); err != nil {
		t.Fatalf("after refresh: %v", err)
	}
	if src.refresh != 1 {
		t.Errorf("refreshed %d times", src.refresh)
	}
	// A source whose refresh cannot help does not loop.
	stuck := &refreshing{tok: "expired"}
	f.Token = "never"
	c = newClient(t, f, func(c *mcp.Config) { c.Token = stuck })
	if _, err := c.ListTools(context.Background()); !errors.Is(err, mcp.ErrUnauthorized) || stuck.refresh != 1 {
		t.Fatalf("err=%v refreshes=%d", err, stuck.refresh)
	}
}

func TestServerDownIsAnError(t *testing.T) {
	f := newFixture(t)
	f.Down = true
	_, err := newClient(t, f).ListTools(context.Background())
	var he *mcp.HTTPError
	if !errors.As(err, &he) || he.Status != 503 {
		t.Fatalf("err = %v", err)
	}
	f.srv.Close()
	if _, err := newClient(t, f).ListTools(context.Background()); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("closed server err = %v", err)
	}
}

func TestOversizedResultIsCappedWithMarker(t *testing.T) {
	f := newFixture(t)
	f.addTools(1)
	f.CallText = func(string, map[string]any) (string, bool) { return strings.Repeat("é", 5000), false } // 10000 bytes
	c := newClient(t, f, func(c *mcp.Config) { c.MaxResultBytes = 1001 })
	res, err := c.CallTool(context.Background(), "tool_00", nil)
	if err != nil || !res.Truncated {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	text := res.Text()
	if !strings.Contains(text, "[truncated: ") || !strings.HasPrefix(text, "éé") {
		t.Fatalf("no marker or content: %q", text[len(text)-60:])
	}
	body := strings.SplitN(text, "\n[truncated", 2)[0]
	if len(body) > 1001 || strings.ContainsRune(body, '�') {
		t.Errorf("body %d bytes, split rune: %v", len(body), strings.ContainsRune(body, '�'))
	}
	if res.OmittedBytes != 10000-len(body) {
		t.Errorf("omitted %d, want %d", res.OmittedBytes, 10000-len(body))
	}
}

func TestResponseBodyBeyondHardCapFailsCleanly(t *testing.T) {
	f := newFixture(t)
	f.addTools(1)
	f.CallText = func(string, map[string]any) (string, bool) { return strings.Repeat("x", 5000), false }
	c := newClient(t, f, func(c *mcp.Config) { c.MaxResponseBytes = 2000 })
	if _, err := c.CallTool(context.Background(), "tool_00", nil); !errors.Is(err, mcp.ErrResponseTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestListChangedMarksStaleOverSSE(t *testing.T) {
	f := newFixture(t)
	f.SSE = true
	f.NotifyOnCall = true
	f.addTools(2)
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	if c.Stale() {
		t.Fatal("stale before any notification")
	}
	if _, err := c.CallTool(ctx, "tool_00", nil); err != nil {
		t.Fatal(err)
	}
	if !c.Stale() {
		t.Fatal("list_changed in the call stream did not mark the snapshot stale")
	}
	if _, err := c.ListTools(ctx); err != nil || c.Stale() {
		t.Fatalf("refresh did not clear stale: %v", err)
	}
}

func TestListenStreamMarksStale(t *testing.T) {
	f := newFixture(t)
	f.SSE = true
	c := newClient(t, f)
	if err := c.Listen(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !c.Stale() {
		t.Fatal("listen stream notification ignored")
	}
	f.SSE = false
	if err := newClient(t, f).Listen(context.Background()); !errors.Is(err, mcp.ErrListenUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestSessionLossReinitializesOnce(t *testing.T) {
	f := newFixture(t)
	f.addTools(1)
	c := newClient(t, f)
	ctx := context.Background()
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.DropSession = true
	f.Session = "sess-2"
	f.mu.Unlock()
	if _, err := c.CallTool(ctx, "tool_00", nil); err != nil {
		t.Fatalf("call after session loss: %v", err)
	}
	if c.SessionID() != "sess-2" {
		t.Errorf("session = %q", c.SessionID())
	}
	want := []string{"initialize", "notifications/initialized", "tools/list", "tools/call", "initialize", "notifications/initialized", "tools/call"}
	if got := f.methods(); !reflect.DeepEqual(got, want) {
		t.Errorf("sequence %v\nwant     %v", got, want)
	}
}

func customServer(t *testing.T, h http.HandlerFunc) *mcp.Config {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &mcp.Config{URL: srv.URL + "/mcp", RequestTimeout: 5 * time.Second}
}

func TestCancellationAndTimeout(t *testing.T) {
	cfg := customServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice a closed connection
		<-r.Context().Done()
	})
	c, _ := mcp.New(*cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := c.ListTools(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel err = %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Error("cancellation was not prompt")
	}
	cfg.RequestTimeout = 100 * time.Millisecond
	c, _ = mcp.New(*cfg)
	if _, err := c.ListTools(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout err = %v", err)
	}
}

func TestContentReduction(t *testing.T) {
	cfg := customServer(t, func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage
			Method string
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		switch m.Method {
		case "initialize":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"x","version":"1"}}}`))
		case "tools/call":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"content":[{"type":"text","text":"hi"},{"type":"image","mimeType":"image/png","data":"AAAAAAAAAAAA"},{"type":"resource","resource":{"uri":"file:///a","mimeType":"text/plain","text":"inline"}}],"isError":true}}`))
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	})
	c, _ := mcp.New(*cfg)
	res, err := c.CallTool(context.Background(), "t", nil)
	if err != nil || !res.IsError {
		t.Fatalf("%+v %v", res, err)
	}
	want := "hi\n[image image/png: 9 bytes of data not included]\ninline"
	if res.Text() != want {
		t.Errorf("text = %q", res.Text())
	}
}

func TestRPCErrorIsTyped(t *testing.T) {
	cfg := customServer(t, func(w http.ResponseWriter, r *http.Request) {
		var m struct {
			ID     json.RawMessage
			Method string
		}
		_ = json.NewDecoder(r.Body).Decode(&m)
		w.Header().Set("Content-Type", "application/json")
		if m.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"result":{"protocolVersion":"2025-06-18","capabilities":{}}}`))
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(m.ID) + `,"error":{"code":-32602,"message":"unknown tool"}}`))
	})
	c, _ := mcp.New(*cfg)
	var rpc *mcp.RPCError
	if _, err := c.CallTool(context.Background(), "nope", nil); !errors.As(err, &rpc) || rpc.Code != -32602 {
		t.Fatalf("err = %v", err)
	}
}
