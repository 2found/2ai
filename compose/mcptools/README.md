# mcptools

Assembles [`feature/mcp`](../../feature/mcp/README.md) servers with
[`feature/plugins/toolsearch`](../../feature/plugins/toolsearch/README.md): each
server becomes one deferred group, so the model sees one prompt line per server
and loads the schemas it needs with `tool_search`.

```go
srv := mcp.NewServer("gmail-founder", client) // host-chosen connection id
srv.Summary = "read, search, draft, send mail"
plugin := mcptools.Plugin([]*mcp.Server{srv}, mcptools.Options{
    Name: func(server, tool string) string { return "mcp__" + server + "__" + tool },
})
agent, _ := agentcore.Build(agentcore.ConfigPlugin(cfg), plugin)
```

The host grants `tool_search` and each op id through the permission policy;
loading a tool grants nothing.

At each run start a server whose snapshot is missing or stale (never loaded, or
`list_changed` seen) is refreshed within `RefreshTimeout`. A server that cannot be
listed keeps its previous snapshot; with none it shows as `unavailable (...)` in
the prompt and contributes no tools. Listing never aborts a run, and neither does
a failing call: a 401, a down server and an oversized result all reach the model
as tool results.
