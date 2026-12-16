// Package mcptools assembles MCP servers with deferred tool loading: each
// server becomes one toolsearch group, so the model sees one prompt line per
// server and loads schemas through tool_search. It is the only place the MCP
// client and the toolsearch plugin meet; neither imports the other.
//
// The host supplies the servers (URL, HTTP client, token source), the naming
// function that fixes each tool's op id, and grants tool_search plus the op ids
// it wants callable through the agent's permission policy.
package mcptools

import (
	"context"
	"errors"
	"time"

	"github.com/2found/2ai/core/agentcore"
	"github.com/2found/2ai/feature/mcp"
	"github.com/2found/2ai/feature/plugins/toolsearch"
)

// Options configure Plugin.
type Options struct {
	// Name chooses each tool's op id. Required.
	Name mcp.NameFunc
	// RefreshTimeout bounds the tool-list refresh a run start may wait for per
	// server. Zero means 15 s.
	RefreshTimeout time.Duration
	// MaxResults bounds one tool_search; zero means toolsearch.DefaultMaxResults.
	MaxResults int
}

// Plugin returns the deferred-tool plugin for servers. At each run start it
// refreshes a server whose snapshot is missing or stale; a server that cannot
// be reached keeps its previous snapshot, or, with none, shows as unavailable
// in the prompt (with a reason the model can relay) and contributes no tools.
// A failure to list never aborts the run.
func Plugin(servers []*mcp.Server, opts Options) toolsearch.Plugin {
	if opts.RefreshTimeout <= 0 {
		opts.RefreshTimeout = 15 * time.Second
	}
	return toolsearch.Plugin{
		MaxResults: opts.MaxResults,
		Resolve: func(ctx context.Context, _ agentcore.RunInfo) ([]toolsearch.Group, error) {
			if opts.Name == nil {
				return nil, errors.New("mcptools: Options.Name is required")
			}
			groups := make([]toolsearch.Group, 0, len(servers))
			for _, s := range servers {
				g := toolsearch.Group{ID: s.ID}
				var refreshErr error
				if s.Stale() {
					rctx, cancel := context.WithTimeout(ctx, opts.RefreshTimeout)
					refreshErr = s.Refresh(rctx)
					cancel()
				}
				if refreshErr != nil && !s.Loaded() {
					g.Unavailable = Reason(refreshErr)
					groups = append(groups, g)
					continue
				}
				g.Summary = s.Line()
				g.Tools = s.AgentTools(opts.Name)
				groups = append(groups, g)
			}
			return groups, nil
		},
	}
}

// Reason words a connection failure for the model without server detail.
func Reason(err error) string {
	switch {
	case errors.Is(err, mcp.ErrUnauthorized):
		return "sign-in needed; ask the user to reconnect it"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	return "not reachable right now"
}
