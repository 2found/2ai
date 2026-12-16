package mcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/feature/mcp"
)

func TestServerSnapshotNamingAndRuns(t *testing.T) {
	f := newFixture(t)
	f.Tools = []map[string]any{
		{"name": "search", "description": "Find mail", "inputSchema": map[string]any{"type": "object"}, "annotations": map[string]any{"readOnlyHint": true}},
		{"name": "send", "description": "Send mail", "inputSchema": map[string]any{"type": "object"}},
	}
	srv := mcp.NewServer("gmail", newClient(t, f))
	if !srv.Stale() || srv.Loaded() {
		t.Fatal("new server should be stale and unloaded")
	}
	if err := srv.Refresh(context.Background()); err != nil || srv.Stale() || len(srv.Tools()) != 2 {
		t.Fatalf("refresh: %v stale=%v", err, srv.Stale())
	}
	if got := srv.Line(); got != "search, send" {
		t.Errorf("line = %q", got)
	}
	srv.Summary = "read and send mail"
	if srv.Line() != "read and send mail" {
		t.Error("summary ignored")
	}

	tools := srv.AgentTools(func(server, tool string) string { return "mcp__" + server + "__" + tool })
	if tools[0].Name() != "mcp__gmail__search" || tools[1].Schema().Name != "mcp__gmail__send" || tools[1].Schema().Description != "Send mail" {
		t.Fatalf("names/schema: %v %+v", tools[0].Name(), tools[1].Schema())
	}
	if p, ok := tools[0].(agentcore.ParallelTool); !ok || !p.Parallel() {
		t.Error("read-only tool should run in parallel")
	}
	if p := tools[1].(agentcore.ParallelTool); p.Parallel() {
		t.Error("a tool without a read-only hint must stay sequential")
	}
	if e, ok := tools[0].(agentcore.ExternalContentTool); !ok || !e.ExternalContent() {
		t.Error("results must be framed as external content")
	}
	// The call goes out under the server's own tool name, not the op id.
	out, err := tools[1].Run(context.Background(), `{"to":"x"}`)
	if err != nil || out != "ok:send" {
		t.Fatalf("run: %q %v", out, err)
	}

	f.CallText = func(string, map[string]any) (string, bool) { return "mailbox is read-only", true }
	if _, err := tools[1].Run(context.Background(), `{}`); err == nil || !strings.Contains(err.Error(), "mailbox is read-only") {
		t.Errorf("tool-level failure: %v", err)
	}
	f.mu.Lock()
	f.Token = "other"
	f.mu.Unlock()
	_, err = tools[1].Run(context.Background(), `{}`)
	if !errors.Is(err, mcp.ErrUnauthorized) || !strings.Contains(err.Error(), "needs authorization again") {
		t.Errorf("auth failure: %v", err)
	}
	f.mu.Lock()
	f.Token, f.Down = "", true
	f.mu.Unlock()
	if _, err := tools[1].Run(context.Background(), `{}`); err == nil || !strings.Contains(err.Error(), `connection "gmail" failed`) {
		t.Errorf("down: %v", err)
	}
	// A failed refresh keeps the last snapshot.
	if err := srv.Refresh(context.Background()); err == nil || len(srv.Tools()) != 2 || !srv.Loaded() {
		t.Errorf("snapshot lost on failed refresh: %v", err)
	}
}
