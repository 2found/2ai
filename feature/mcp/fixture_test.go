package mcp_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fixture is a scriptable streamable-HTTP MCP server.
type fixture struct {
	t   *testing.T
	srv *httptest.Server

	mu           sync.Mutex
	SSE          bool   // answer requests as SSE streams
	Token        string // required bearer token ("" = open)
	Session      string // session id issued on initialize
	Version      string // protocol version to answer with
	Tools        []map[string]any
	PageSize     int // tools per tools/list page; 0 = all
	CallText     func(name string, args map[string]any) (text string, isError bool)
	Requests     []rec // every POST seen
	DropSession  bool  // next non-initialize POST answers 404 once
	NotifyOnCall bool  // emit list_changed before a tools/call response (SSE)
	Down         bool
	WWWAuth      string
}

type rec struct {
	Method  string
	Session string
	Version string
	Auth    string
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, Version: "2025-06-18", Session: "sess-1", CallText: func(name string, _ map[string]any) (string, bool) { return "ok:" + name, false }}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) URL() string { return f.srv.URL + "/mcp" }

func (f *fixture) addTools(n int) {
	for i := 0; i < n; i++ {
		f.Tools = append(f.Tools, map[string]any{
			"name": fmt.Sprintf("tool_%02d", i), "description": fmt.Sprintf("does thing %d", i),
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
		})
	}
}

func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Down {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if f.Token != "" && r.Header.Get("Authorization") != "Bearer "+f.Token {
		wa := f.WWWAuth
		if wa == "" {
			wa = `Bearer resource_metadata="` + f.srv.URL + `/.well-known/oauth-protected-resource", scope="mail.read"`
		}
		w.Header().Set("WWW-Authenticate", wa)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet {
		if !f.SSE {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusOK)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(body, &msg)
	f.Requests = append(f.Requests, rec{msg.Method, r.Header.Get("Mcp-Session-Id"), r.Header.Get("MCP-Protocol-Version"), r.Header.Get("Authorization")})
	if msg.Method == "" { // a reply to a server request
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if f.DropSession && msg.Method != "initialize" {
		f.DropSession = false
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	if len(msg.ID) == 0 { // notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	notify := false
	switch msg.Method {
	case "initialize":
		if f.Session != "" {
			w.Header().Set("Mcp-Session-Id", f.Session)
		}
		result = map[string]any{
			"protocolVersion": f.Version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
			"serverInfo":      map[string]any{"name": "fixture", "version": "1"},
			"instructions":    "fixture server",
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		var p struct{ Cursor string }
		_ = json.Unmarshal(msg.Params, &p)
		start := 0
		fmt.Sscanf(p.Cursor, "c%d", &start)
		end := len(f.Tools)
		next := ""
		if f.PageSize > 0 && start+f.PageSize < end {
			end = start + f.PageSize
			next = fmt.Sprintf("c%d", end)
		}
		page := map[string]any{"tools": f.Tools[start:end]}
		if next != "" {
			page["nextCursor"] = next
		}
		result = page
	case "tools/call":
		var p struct {
			Name      string
			Arguments map[string]any
		}
		_ = json.Unmarshal(msg.Params, &p)
		notify = f.NotifyOnCall
		text, isErr := f.CallText(p.Name, p.Arguments)
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": isErr}
	default:
		f.reply(w, msg.ID, nil, map[string]any{"code": -32601, "message": "no such method"}, false)
		return
	}
	f.reply(w, msg.ID, result, nil, notify)
}

func (f *fixture) reply(w http.ResponseWriter, id json.RawMessage, result, rpcErr any, notify bool) {
	out := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if rpcErr != nil {
		out["error"] = rpcErr
	} else {
		out["result"] = result
	}
	data, _ := json.Marshal(out)
	if !f.SSE {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(data)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, ": priming\n\n")
	if notify {
		fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
	}
	fmt.Fprint(w, "id: 1\ndata: ", strings.ReplaceAll(string(data), "\n", ""), "\n\n")
}

func (f *fixture) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.Requests {
		out = append(out, r.Method)
	}
	return out
}
