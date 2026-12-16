package mcptools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/2found/2ai/compose/mcptools"
	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/core/ai"
	"github.com/2found/2ai/feature/mcp"
	"github.com/2found/2ai/feature/plugins/toolsearch"
)

// mcpServer is a compact fixture: N tools, bearer auth, JSON or SSE replies.
type mcpServer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	n     int
	token string
	sse   bool
	down  bool
	big   int
	calls []string
}

func newMCPServer(t *testing.T, n int) *mcpServer {
	s := &mcpServer{n: n}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *mcpServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		http.Error(w, "down", 503)
		return
	}
	if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="http://x/.well-known/oauth-protected-resource"`)
		http.Error(w, "no", 401)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var m struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	_ = json.Unmarshal(body, &m)
	if len(m.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	switch m.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "s1")
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "fx", "version": "1"}}
	case "tools/list":
		var tools []any
		for i := 0; i < s.n; i++ {
			tools = append(tools, map[string]any{"name": fmt.Sprintf("tool_%02d", i), "description": fmt.Sprintf("operation number %d for ledger reports", i),
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}})
		}
		tools[7%s.n] = map[string]any{"name": "send_invoice", "description": "Email an invoice to a customer", "inputSchema": map[string]any{"$schema": "https://json-schema.org/draft/2020-12/schema", "type": "object", "additionalProperties": false, "properties": map[string]any{"to": map[string]any{"type": "string"}}, "required": []string{"to"}}}
		result = map[string]any{"tools": tools}
	case "tools/call":
		s.calls = append(s.calls, m.Params.Name)
		text := "sent via " + m.Params.Name
		if s.big > 0 {
			text = strings.Repeat("0123456789", s.big/10)
		}
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	}
	out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(m.ID), "result": result})
	if s.sse {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", out)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func (s *mcpServer) server(t *testing.T, id string, mutate ...func(*mcp.Config)) *mcp.Server {
	cfg := mcp.Config{URL: s.srv.URL, RequestTimeout: 5 * time.Second}
	for _, m := range mutate {
		m(&cfg)
	}
	c, err := mcp.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return mcp.NewServer(id, c)
}

func opID(server, tool string) string { return "mcp__" + server + "__" + tool }

// recorder is a scripted model that records what each request offered.
type recorder struct {
	mu       sync.Mutex
	script   []ai.Message
	turn     int
	tools    [][]string
	systems  []string
	toolText []string // last tool result text seen per request
}

func (r *recorder) stream(ctx context.Context, model json.RawMessage, view ai.TranscriptContext, opts map[string]any) (*ai.AssistantMessageEventStream, error) {
	r.mu.Lock()
	messages := ai.ResolveTranscript(view, false).Messages()
	var names []string
	for _, tool := range ai.GetCurrentTools(view.Messages()) {
		names = append(names, tool.Name)
	}
	r.tools = append(r.tools, names)
	system := ""
	for _, m := range messages {
		if m.Role == "system" {
			system += ai.ContentText(m.Content)
			for _, section := range m.Sections {
				if section.Value != nil {
					system += *section.Value
				}
			}
		}
	}
	r.systems = append(r.systems, system)
	last := ""
	for _, m := range messages {
		if m.Role == "toolResult" {
			last = ai.ContentText(m.Content)
		}
	}
	r.toolText = append(r.toolText, last)
	i := r.turn
	r.turn++
	r.mu.Unlock()
	next := ai.Message{Role: "assistant", StopReason: "stop", Content: ai.BlockContent(ai.ContentBlock{Type: "text", Text: "done"})}
	if i < len(r.script) {
		next = r.script[i]
	}
	return ai.ScriptedStream(next)(ctx, model, view, opts)
}

func call(id, name, args string) ai.Message {
	return ai.Message{Role: "assistant", Model: "test", StopReason: "toolUse", Content: ai.BlockContent(ai.ContentBlock{Type: "toolCall", ID: id, Name: name, Arguments: json.RawMessage(args)})}
}

func agentFor(t *testing.T, rec *recorder, allow []string, servers ...*mcp.Server) *agentcore.Agent {
	t.Helper()
	retry := agentcore.RetryPolicy{MaxAttempts: 1}
	provider := &ai.FallbackProvider{Candidates: []ai.FallbackCandidate{{Model: json.RawMessage(`{"id":"test","contextWindow":128000}`), Stream: rec.stream}}}
	a, err := agentcore.Build(
		agentcore.ConfigPlugin(agentcore.Config{NativeProvider: provider, Model: "test", Retry: &retry, Policy: agentcore.NewAllowList(allow...)}),
		mcptools.Plugin(servers, mcptools.Options{Name: opID}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func has(list []string, name string) bool {
	for _, n := range list {
		if n == name {
			return true
		}
	}
	return false
}

// A 40-tool server costs one prompt line and one tool until the model searches;
// the match is then declared and called on the following turn.
func TestDeferredServerSearchActivateCall(t *testing.T) {
	for _, sse := range []bool{false, true} {
		t.Run(map[bool]string{false: "json", true: "sse"}[sse], func(t *testing.T) {
			fx := newMCPServer(t, 40)
			fx.sse = sse
			srv := fx.server(t, "ledger")
			srv.Summary = "reports and invoices"
			rec := &recorder{script: []ai.Message{
				call("c1", toolsearch.ToolName, `{"query":"invoice"}`),
				call("c2", opID("ledger", "send_invoice"), `{"to":"ana@example.com"}`),
			}}
			a := agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "send_invoice")}, srv)
			res, err := a.Prompt(context.Background(), "invoice Ana")
			if err != nil || res.Final != "done" {
				t.Fatalf("run: %q %v", res.Final, err)
			}
			if len(rec.tools) != 3 {
				t.Fatalf("model turns = %d", len(rec.tools))
			}
			// Turn 1: one tool, one prompt line, no schema of the 40.
			if got := rec.tools[0]; len(got) != 1 || got[0] != toolsearch.ToolName {
				t.Fatalf("turn 1 tools = %v", got)
			}
			if n := strings.Count(rec.systems[0], "- ledger:"); n != 1 || !strings.Contains(rec.systems[0], "- ledger: 40 tools - reports and invoices") {
				t.Fatalf("prompt line missing or repeated (%d):\n%s", n, rec.systems[0])
			}
			if strings.Contains(rec.systems[0], "tool_05") {
				t.Error("a deferred tool name leaked into the prompt")
			}
			// Turn 2: only the match was declared, with the system prompt unchanged.
			if got := rec.tools[1]; len(got) != 2 || !has(got, opID("ledger", "send_invoice")) {
				t.Fatalf("turn 2 tools = %v", got)
			}
			if !strings.Contains(rec.toolText[1], "Email an invoice") || !strings.Contains(rec.toolText[1], `"required":["to"]`) {
				t.Errorf("search result lacks the schema: %q", rec.toolText[1])
			}
			if rec.systems[1] != rec.systems[0] {
				t.Error("activation rewrote the system prompt")
			}
			// Turn 3 sees the call's result, framed as external content.
			if !strings.Contains(rec.toolText[2], "sent via send_invoice") || !strings.Contains(rec.toolText[2], "external_content") {
				t.Errorf("call result = %q", rec.toolText[2])
			}
			if len(fx.calls) != 1 || fx.calls[0] != "send_invoice" {
				t.Errorf("server saw %v", fx.calls)
			}
		})
	}
}

func TestCallingAnUnloadedToolIsRefused(t *testing.T) {
	fx := newMCPServer(t, 10)
	rec := &recorder{script: []ai.Message{call("c1", opID("ledger", "tool_01"), `{}`)}}
	a := agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "tool_01")}, fx.server(t, "ledger"))
	if _, err := a.Prompt(context.Background(), "go"); err != nil {
		t.Fatalf("run crashed: %v", err)
	}
	if len(fx.calls) != 0 {
		t.Errorf("an undeclared tool reached the server: %v", fx.calls)
	}
}

func TestAuthFailureIsAToolErrorNotACrash(t *testing.T) {
	fx := newMCPServer(t, 10)
	srv := fx.server(t, "ledger", func(c *mcp.Config) { c.Token = fixedToken("good") })
	fx.token = "good"
	rec := &recorder{script: []ai.Message{
		call("c1", toolsearch.ToolName, `{"query":"invoice"}`),
		call("c2", opID("ledger", "send_invoice"), `{"to":"a@b.c"}`),
	}}
	a := agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "send_invoice")}, srv)
	// The token is revoked after the snapshot loads, before the call.
	if err := srv.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	fx.mu.Lock()
	fx.token = "rotated"
	fx.mu.Unlock()
	res, err := a.Prompt(context.Background(), "go")
	if err != nil || res.Final != "done" {
		t.Fatalf("run should survive a 401: %q %v", res.Final, err)
	}
	if len(rec.tools) != 3 {
		t.Fatalf("turns = %d (the run did not go on after the tool error)", len(rec.tools))
	}
	if len(rec.toolText) < 3 {
		t.Fatal("no result for the failed call")
	}
	// The run's tool trace marks the call failed.
	var failed bool
	for _, tr := range res.Tools {
		if tr.Tool == opID("ledger", "send_invoice") && tr.Error != "" {
			failed = true
			if !strings.Contains(tr.Error, "needs authorization again") {
				t.Errorf("error = %q", tr.Error)
			}
		}
	}
	if !failed {
		t.Errorf("no failed trace for the call: %+v", res.Tools)
	}
	if _, err := srv.Client.ListTools(context.Background()); !errors.Is(err, mcp.ErrUnauthorized) {
		t.Errorf("typed error lost: %v", err)
	}
}

type fixedToken string

func (f fixedToken) Token(context.Context) (string, error) { return string(f), nil }

func TestServerDownIsAToolErrorAndAnUnavailableLine(t *testing.T) {
	// Down at run start with no snapshot: the prompt says so, the run goes on.
	fx := newMCPServer(t, 10)
	fx.down = true
	rec := &recorder{script: []ai.Message{call("c1", toolsearch.ToolName, `{"query":"invoice"}`)}}
	a := agentFor(t, rec, []string{toolsearch.ToolName}, fx.server(t, "ledger"))
	res, err := a.Prompt(context.Background(), "go")
	if err != nil || res.Final != "done" {
		t.Fatalf("run: %q %v", res.Final, err)
	}
	if !strings.Contains(rec.systems[0], "- ledger: unavailable (not reachable right now)") {
		t.Errorf("prompt: %s", rec.systems[0])
	}
	if !strings.Contains(rec.toolText[1], "Unavailable groups: ledger") {
		t.Errorf("search result: %q", rec.toolText[1])
	}

	// Down after the snapshot loaded: the call is a tool error.
	up := newMCPServer(t, 10)
	srv := up.server(t, "ledger")
	if err := srv.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	up.down = true
	up.mu.Unlock()
	rec = &recorder{script: []ai.Message{
		call("c1", toolsearch.ToolName, `{"query":"invoice"}`),
		call("c2", opID("ledger", "send_invoice"), `{"to":"a@b.c"}`),
	}}
	a = agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "send_invoice")}, srv)
	res, err = a.Prompt(context.Background(), "go")
	if err != nil || res.Final != "done" {
		t.Fatalf("run crashed on a down server: %q %v", res.Final, err)
	}
	var sawErr bool
	for _, tr := range res.Tools {
		sawErr = sawErr || (tr.Tool == opID("ledger", "send_invoice") && strings.Contains(tr.Error, "failed"))
	}
	if !sawErr {
		t.Errorf("expected a failed trace: %+v", res.Tools)
	}
}

func TestOversizedResultIsCappedInTheRun(t *testing.T) {
	fx := newMCPServer(t, 10)
	fx.big = 100_000
	srv := fx.server(t, "ledger", func(c *mcp.Config) { c.MaxResultBytes = 4000 })
	rec := &recorder{script: []ai.Message{
		call("c1", toolsearch.ToolName, `{"query":"invoice"}`),
		call("c2", opID("ledger", "send_invoice"), `{"to":"a@b.c"}`),
	}}
	a := agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "send_invoice")}, srv)
	if res, err := a.Prompt(context.Background(), "go"); err != nil || res.Final != "done" {
		t.Fatalf("run: %q %v", res.Final, err)
	}
	got := rec.toolText[2]
	if !strings.Contains(got, "[truncated: ") || len(got) > 6000 {
		t.Errorf("result of %d bytes without a marker: %.80q", len(got), got)
	}
}

func TestSearchCheckpointKeepsActivation(t *testing.T) {
	fx := newMCPServer(t, 10)
	srv := fx.server(t, "ledger")
	rec := &recorder{script: []ai.Message{call("c1", toolsearch.ToolName, `{"query":"invoice"}`)}}
	a := agentFor(t, rec, []string{toolsearch.ToolName, opID("ledger", "send_invoice")}, srv)
	res, err := a.Prompt(context.Background(), "go")
	if err != nil || len(res.NativeState) == 0 {
		t.Fatalf("run: %v state=%d", err, len(res.NativeState))
	}
	var checkpoint struct {
		Plugins map[string]json.RawMessage
	}
	if err := json.Unmarshal(res.NativeState, &checkpoint); err != nil || !strings.Contains(string(checkpoint.Plugins["toolsearch"]), opID("ledger", "send_invoice")) {
		t.Fatalf("checkpoint lacks the activation: %s (%v)", res.NativeState, err)
	}
}

// A resumed run declares the tools its transcript already used, without a
// second search.
func TestResumedRunKeepsLoadedTools(t *testing.T) {
	fx := newMCPServer(t, 10)
	srv := fx.server(t, "ledger")
	allow := []string{toolsearch.ToolName, opID("ledger", "send_invoice")}
	first := &recorder{script: []ai.Message{call("c1", toolsearch.ToolName, `{"query":"invoice"}`)}}
	res, err := agentFor(t, first, allow, srv).Prompt(context.Background(), "go")
	if err != nil || len(res.NativeState) == 0 {
		t.Fatalf("first run: %v", err)
	}
	second := &recorder{}
	resumed := agentFor(t, second, allow, srv)
	if _, err := resumed.RunNative(context.Background(), agentcore.NativeRun{State: res.NativeState, Input: []agentcore.Message{{Role: agentcore.RoleUser, Content: "again"}}}); err != nil {
		t.Fatal(err)
	}
	if got := second.tools[0]; !has(got, opID("ledger", "send_invoice")) {
		t.Errorf("resumed run lost the loaded tool: %v", got)
	}
}
