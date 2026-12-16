package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/2found/2ai/core/agentcore"
)

// Server pairs a Client with a snapshot of the server's tools and turns them
// into agentcore tools. ID is the host's name for the connection (it appears in
// the naming function and in prompts); the server's own name is not trusted for
// that.
type Server struct {
	// ID identifies the connection to the host, for example "gmail-founder".
	ID string
	// Summary is the short phrase after the tool count in the prompt line.
	// Empty means the first few tool names.
	Summary string
	Client  *Client

	mu    sync.Mutex
	tools []Tool
	have  bool
}

// NewServer wraps a client under a host-chosen id.
func NewServer(id string, c *Client) *Server { return &Server{ID: id, Client: c} }

// Refresh reloads the tool snapshot from the server. On failure the previous
// snapshot is kept.
func (s *Server) Refresh(ctx context.Context) error {
	tools, err := s.Client.ListTools(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.tools, s.have = tools, true
	s.mu.Unlock()
	return nil
}

// Tools returns a copy of the current snapshot.
func (s *Server) Tools() []Tool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Tool(nil), s.tools...)
}

// Loaded reports whether a snapshot was ever taken.
func (s *Server) Loaded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.have
}

// Stale reports that the snapshot should be refreshed: never taken, or the
// server announced a change.
func (s *Server) Stale() bool { return !s.Loaded() || s.Client.Stale() }

// Line is the phrase for a prompt line: the host's Summary, or up to five tool
// names.
func (s *Server) Line() string {
	if s.Summary != "" {
		return s.Summary
	}
	tools := s.Tools()
	var names []string
	for i, t := range tools {
		if i == 5 {
			names = append(names, "...")
			break
		}
		names = append(names, t.Name)
	}
	return strings.Join(names, ", ")
}

// NameFunc chooses the op id (the name the model calls and the permission
// policy grants) for a server tool. It must be deterministic and unique per
// (server, tool), and should satisfy provider tool-name rules (letters, digits,
// underscore, hyphen; at most 64 characters).
type NameFunc func(serverID, tool string) string

// AgentTools adapts the snapshot to agentcore tools named by name. Each call
// goes to the server under the tool's own name. Failures are tool errors: an
// authorization failure carries the *AuthError (errors.Is(err, ErrUnauthorized)
// holds), a server that is down says so, and a server-side tool failure returns
// the server's own text. None of them aborts the run.
func (s *Server) AgentTools(name NameFunc) []agentcore.Tool {
	tools := s.Tools()
	out := make([]agentcore.Tool, 0, len(tools))
	for _, t := range tools {
		out = append(out, &agentTool{server: s, tool: t, name: name(s.ID, t.Name)})
	}
	return out
}

type agentTool struct {
	server *Server
	tool   Tool
	name   string
}

func (t *agentTool) Name() string { return t.name }

func (t *agentTool) Schema() agentcore.ToolSchema {
	desc := t.tool.Description
	if desc == "" {
		desc = t.tool.Title
	}
	params := t.tool.InputSchema
	if params == nil {
		params = map[string]any{"type": "object"}
	}
	return agentcore.ToolSchema{Name: t.name, Description: desc, Parameters: params}
}

// Parallel lets read-only tools (by the server's own hint) run concurrently.
func (t *agentTool) Parallel() bool {
	a := t.tool.Annotations
	return a != nil && a.ReadOnlyHint != nil && *a.ReadOnlyHint
}

func (t *agentTool) Run(ctx context.Context, args string) (string, error) {
	res, err := t.server.Client.CallTool(ctx, t.tool.Name, []byte(args))
	if err != nil {
		var auth *AuthError
		if errors.As(err, &auth) {
			return "", fmt.Errorf("%s: connection %q needs authorization again (HTTP %d); ask the user to reconnect it: %w", t.name, t.server.ID, auth.Status, err)
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("%s: connection %q failed: %w", t.name, t.server.ID, err)
	}
	text := res.Text()
	if res.IsError {
		if text == "" {
			text = "the server reported an error without details"
		}
		return "", fmt.Errorf("%s: %s", t.name, text)
	}
	return text, nil
}

// ExternalContent frames results as untrusted data: an MCP server is a third
// party, and what it returns must not read as instructions.
func (t *agentTool) ExternalContent() bool { return true }
